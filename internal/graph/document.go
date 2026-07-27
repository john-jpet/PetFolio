package graph

import (
	"context"
	"fmt"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// DocumentNode is a documentation file and its parsed structure (spec §13.8).
type DocumentNode struct {
	ID     string
	FileID string
	Path   string
	Title  string
	// ContentHash lets an unchanged document skip re-chunking entirely.
	ContentHash string
	Provenance  Provenance
	Sections    []DocumentSectionNode
}

// DocumentSectionNode is a heading-delimited region.
type DocumentSectionNode struct {
	ID          string
	Title       string
	HeadingPath string
	Level       int
	StartLine   int
	EndLine     int
	Chunks      []DocumentChunkNode
}

// DocumentChunkNode is an embeddable unit of documentation.
type DocumentChunkNode struct {
	ID          string
	Ordinal     int
	Text        string
	HeadingPath string
	StartLine   int
	EndLine     int
	ContentHash string
	CodeBlocks  []string
	// SymbolIDs, FileIDs and DirectoryIDs are references already resolved
	// against the graph. Unresolvable mentions are dropped rather than left
	// dangling.
	SymbolIDs    []string
	FileIDs      []string
	DirectoryIDs []string
}

// ApplyDocument upserts a document with its sections and chunks.
func (w *Writer) ApplyDocument(ctx context.Context, d DocumentNode) error {
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		if _, err := tx.Run(ctx, `
			MERGE (doc:Document {id: $id})
			SET doc.title        = $title,
			    doc.name         = $title,
			    doc.path         = $path,
			    doc.contentHash  = $contentHash,
			    doc.repositoryId = $repositoryId,
			    doc += $prov,
			    doc.updatedAt    = datetime()
			WITH doc
			MATCH (f:File {id: $fileId})
			MERGE (f)-[:HAS_DOCUMENT]->(doc)`,
			map[string]any{
				"id": d.ID, "title": d.Title, "path": d.Path,
				"contentHash": d.ContentHash, "fileId": d.FileID,
				"repositoryId": d.Provenance.RepositoryID,
				"prov":         provenanceMap(d.Provenance),
			}); err != nil {
			return fmt.Errorf("merging document %q: %w", d.Path, err)
		}

		for _, s := range d.Sections {
			if _, err := tx.Run(ctx, `
				MERGE (sec:DocumentSection {id: $id})
				SET sec.title        = $title,
				    sec.name         = $title,
				    sec.headingPath  = $headingPath,
				    sec.level        = $level,
				    sec.startLine    = $startLine,
				    sec.endLine      = $endLine,
				    sec.repositoryId = $repositoryId
				WITH sec
				MATCH (doc:Document {id: $documentId})
				MERGE (doc)-[:CONTAINS]->(sec)`,
				map[string]any{
					"id": s.ID, "title": s.Title, "headingPath": s.HeadingPath,
					"level": s.Level, "startLine": s.StartLine, "endLine": s.EndLine,
					"documentId": d.ID, "repositoryId": d.Provenance.RepositoryID,
				}); err != nil {
				return fmt.Errorf("merging section %q: %w", s.HeadingPath, err)
			}

			if len(s.Chunks) == 0 {
				continue
			}
			rows := make([]map[string]any, 0, len(s.Chunks))
			for _, c := range s.Chunks {
				rows = append(rows, map[string]any{
					"id": c.ID, "ordinal": c.Ordinal, "text": c.Text,
					"headingPath": c.HeadingPath, "startLine": c.StartLine,
					"endLine": c.EndLine, "contentHash": c.ContentHash,
					"codeBlocks": c.CodeBlocks,
					"path":       d.Path, "fileId": d.FileID,
					"sourceCommit": d.Provenance.Commit,
					"repositoryId": d.Provenance.RepositoryID,
				})
			}
			if _, err := tx.Run(ctx, `
				UNWIND $rows AS row
				MERGE (ch:DocumentationChunk {id: row.id})
				SET ch.ordinal      = row.ordinal,
				    ch.text         = row.text,
				    ch.headingPath  = row.headingPath,
				    ch.startLine    = row.startLine,
				    ch.endLine      = row.endLine,
				    ch.contentHash  = row.contentHash,
				    ch.codeBlocks   = row.codeBlocks,
				    ch.path         = row.path,
				    ch.fileId       = row.fileId,
				    ch.sourceCommit = row.sourceCommit,
				    ch.repositoryId = row.repositoryId,
				    ch.updatedAt    = datetime()
				WITH ch
				MATCH (sec:DocumentSection {id: $sectionId})
				MERGE (sec)-[:CONTAINS]->(ch)`,
				map[string]any{"rows": rows, "sectionId": s.ID}); err != nil {
				return fmt.Errorf("merging chunks for %q: %w", s.HeadingPath, err)
			}

			// Link documentation to the code it describes (spec §11.5
			// `Symbol DOCUMENTED_BY DocumentationChunk`). This is what lets a
			// question answered from prose also cite the implementing symbol.
			var symLinks, fileLinks, dirLinks []map[string]any
			for _, c := range s.Chunks {
				for _, sid := range c.SymbolIDs {
					symLinks = append(symLinks, map[string]any{"chunkId": c.ID, "symbolId": sid})
				}
				for _, fid := range c.FileIDs {
					fileLinks = append(fileLinks, map[string]any{"chunkId": c.ID, "fileId": fid})
				}
				for _, did := range c.DirectoryIDs {
					dirLinks = append(dirLinks, map[string]any{"chunkId": c.ID, "dirId": did})
				}
			}
			if len(dirLinks) > 0 {
				if _, err := tx.Run(ctx, `
					UNWIND $rows AS row
					MATCH (ch:DocumentationChunk {id: row.chunkId})
					MATCH (d:Directory {id: row.dirId})
					MERGE (ch)-[:DESCRIBES_PACKAGE]->(d)`,
					map[string]any{"rows": dirLinks}); err != nil {
					return fmt.Errorf("linking chunks to directories: %w", err)
				}
			}
			if len(symLinks) > 0 {
				if _, err := tx.Run(ctx, `
					UNWIND $rows AS row
					MATCH (ch:DocumentationChunk {id: row.chunkId})
					MATCH (s:Symbol {id: row.symbolId})
					MERGE (ch)-[:DOCUMENTS]->(s)
					MERGE (s)-[:DOCUMENTED_BY]->(ch)`,
					map[string]any{"rows": symLinks}); err != nil {
					return fmt.Errorf("linking chunks to symbols: %w", err)
				}
			}
			if len(fileLinks) > 0 {
				if _, err := tx.Run(ctx, `
					UNWIND $rows AS row
					MATCH (ch:DocumentationChunk {id: row.chunkId})
					MATCH (f:File {id: row.fileId})
					MERGE (ch)-[:REFERENCES_FILE]->(f)`,
					map[string]any{"rows": fileLinks}); err != nil {
					return fmt.Errorf("linking chunks to files: %w", err)
				}
			}
		}
		return nil
	})
}

// DocumentStats counts documentation entities for a repository.
func (r *Reader) DocumentStats(ctx context.Context, repositoryID string) (documents, sections, chunks int64, err error) {
	err = r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, rerr := tx.Run(ctx, `
			MATCH (d:Document {repositoryId: $repositoryId})
			OPTIONAL MATCH (d)-[:CONTAINS]->(s:DocumentSection)
			OPTIONAL MATCH (s)-[:CONTAINS]->(c:DocumentationChunk)
			RETURN count(DISTINCT d) AS documents,
			       count(DISTINCT s) AS sections,
			       count(DISTINCT c) AS chunks`,
			map[string]any{"repositoryId": repositoryID})
		if rerr != nil {
			return rerr
		}
		rec, rerr := res.Single(ctx)
		if rerr != nil {
			return rerr
		}
		documents = intVal(rec, "documents")
		sections = intVal(rec, "sections")
		chunks = intVal(rec, "chunks")
		return nil
	})
	return documents, sections, chunks, err
}

// DirectoryIDsByPath maps directory paths to directory IDs, for resolving the
// package references that dominate architecture documentation.
func (r *Reader) DirectoryIDsByPath(ctx context.Context, repositoryID string) (map[string]string, error) {
	out := map[string]string{}
	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (d:Directory {repositoryId: $repositoryId})
			RETURN d.path AS path, d.id AS id`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			if p := strVal(rec, "path"); p != "" {
				out[p] = strVal(rec, "id")
			}
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("loading directory index for %s: %w", repositoryID, err)
	}
	return out, nil
}

// FileIDsByPath maps repository paths to file IDs, for resolving documentation
// references to real files.
func (r *Reader) FileIDsByPath(ctx context.Context, repositoryID string) (map[string]string, error) {
	out := map[string]string{}
	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (f:File {repositoryId: $repositoryId})
			WHERE coalesce(f.deleted, false) = false
			RETURN f.path AS path, f.id AS id`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			if p := strVal(rec, "path"); p != "" {
				out[p] = strVal(rec, "id")
			}
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("loading file index for %s: %w", repositoryID, err)
	}
	return out, nil
}
