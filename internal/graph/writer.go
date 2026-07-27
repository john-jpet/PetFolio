package graph

import (
	"context"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/john-jpet/petfolio/internal/identity"
	"github.com/john-jpet/petfolio/internal/parser"
	"github.com/john-jpet/petfolio/internal/store"
)

// Writer applies graph mutations.
type Writer struct {
	graph *store.Neo4j
}

// NewWriter constructs a Writer.
func NewWriter(g *store.Neo4j) *Writer { return &Writer{graph: g} }

// EnsureRepository upserts the repository root node.
func (w *Writer) EnsureRepository(ctx context.Context, r RepositoryNode) error {
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		_, err := tx.Run(ctx, `
			MERGE (r:Repository {id: $id})
			SET r.githubId      = $githubId,
			    r.owner         = $owner,
			    r.name          = $name,
			    r.qualifiedName = $fullName,
			    r.description   = $description,
			    r.visibility    = $visibility,
			    r.defaultBranch = $defaultBranch,
			    r.indexedBranch = $indexedBranch,
			    r.indexedCommit = $indexedCommit,
			    r.updatedAt     = datetime()`,
			map[string]any{
				"id": r.ID, "githubId": r.GitHubID, "owner": r.Owner, "name": r.Name,
				"fullName": r.FullName, "description": r.Description, "visibility": r.Visibility,
				"defaultBranch": r.DefaultBranch, "indexedBranch": r.IndexedBranch,
				"indexedCommit": r.IndexedCommit,
			})
		return err
	})
}

// ApplyFile upserts one file, its directory chain, its package, and every
// symbol it declares — in a single transaction.
//
// File-scoped work is transactional per file rather than per repository so that
// one malformed file cannot roll back an entire sync (spec §28.3), while a
// partially-applied *file* remains impossible.
func (w *Writer) ApplyFile(ctx context.Context, f FileNode) error {
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		if err := w.mergeDirectoryChain(ctx, tx, f); err != nil {
			return err
		}
		if err := w.mergeFile(ctx, tx, f); err != nil {
			return err
		}
		if f.Package != "" {
			if err := w.mergePackage(ctx, tx, f); err != nil {
				return err
			}
		}
		if err := w.mergeSymbols(ctx, tx, f); err != nil {
			return err
		}
		return w.mergeImports(ctx, tx, f)
	})
}

// mergeDirectoryChain creates Repository -> Directory -> ... containment.
func (w *Writer) mergeDirectoryChain(ctx context.Context, tx neo4j.ManagedTransaction, f FileNode) error {
	dir := path.Dir(f.Path)
	if dir == "." || dir == "/" {
		return nil // file sits at the repository root
	}

	segments := strings.Split(dir, "/")
	parentID := "" // empty means the repository itself
	accumulated := ""

	for _, seg := range segments {
		if seg == "" {
			continue
		}
		if accumulated == "" {
			accumulated = seg
		} else {
			accumulated += "/" + seg
		}
		dirID := identity.DirectoryID(f.Provenance.RepositoryID, accumulated)

		params := map[string]any{
			"id": dirID, "name": seg, "path": accumulated,
			"repositoryId": f.Provenance.RepositoryID,
			"parentId":     parentID,
		}

		var cypher string
		if parentID == "" {
			cypher = `
				MERGE (d:Directory {id: $id})
				SET d.name = $name, d.path = $path, d.repositoryId = $repositoryId
				WITH d
				MATCH (r:Repository {id: $repositoryId})
				MERGE (r)-[:CONTAINS]->(d)`
		} else {
			cypher = `
				MERGE (d:Directory {id: $id})
				SET d.name = $name, d.path = $path, d.repositoryId = $repositoryId
				WITH d
				MATCH (p:Directory {id: $parentId})
				MERGE (p)-[:CONTAINS]->(d)`
		}
		if _, err := tx.Run(ctx, cypher, params); err != nil {
			return fmt.Errorf("merging directory %q: %w", accumulated, err)
		}
		parentID = dirID
	}
	return nil
}

func (w *Writer) mergeFile(ctx context.Context, tx neo4j.ManagedTransaction, f FileNode) error {
	dir := path.Dir(f.Path)
	parentID := ""
	if dir != "." && dir != "/" {
		parentID = identity.DirectoryID(f.Provenance.RepositoryID, dir)
	}

	params := map[string]any{
		"id": f.ID, "logicalId": f.LogicalID, "path": f.Path,
		"name": path.Base(f.Path), "language": string(f.Language),
		"packageName": f.Package, "contentHash": f.ContentHash,
		"sizeBytes": f.SizeBytes, "repositoryId": f.Provenance.RepositoryID,
		"parentId": parentID,
		"prov":     provenanceMap(f.Provenance),
	}

	// MERGE on the stable id, then overwrite mutable properties: retrying a
	// sync converges on the same node rather than duplicating it (spec §9.6).
	if _, err := tx.Run(ctx, `
		MERGE (f:File {id: $id})
		SET f.logicalId    = $logicalId,
		    f.path         = $path,
		    f.name         = $name,
		    f.language     = $language,
		    f.packageName  = $packageName,
		    f.contentHash  = $contentHash,
		    f.sizeBytes    = $sizeBytes,
		    f.repositoryId = $repositoryId,
		    f.deleted      = false,
		    f += $prov,
		    f.updatedAt    = datetime()`, params); err != nil {
		return fmt.Errorf("merging file %q: %w", f.Path, err)
	}

	var link string
	if parentID == "" {
		link = `MATCH (r:Repository {id: $repositoryId}), (f:File {id: $id}) MERGE (r)-[:CONTAINS]->(f)`
	} else {
		link = `MATCH (d:Directory {id: $parentId}), (f:File {id: $id}) MERGE (d)-[:CONTAINS]->(f)`
	}
	if _, err := tx.Run(ctx, link, params); err != nil {
		return fmt.Errorf("linking file %q to its container: %w", f.Path, err)
	}
	return nil
}

func (w *Writer) mergePackage(ctx context.Context, tx neo4j.ManagedTransaction, f FileNode) error {
	// Package identity is the directory holding the file: Go packages map to
	// directories, and this keeps files in one package on one node.
	pkgPath := path.Dir(f.Path)
	if pkgPath == "." {
		pkgPath = f.Package
	}
	pkgID := identity.PackageID(f.Provenance.RepositoryID, pkgPath)

	_, err := tx.Run(ctx, `
		MERGE (p:Package {id: $id})
		SET p.name = $name, p.path = $path, p.repositoryId = $repositoryId
		WITH p
		MATCH (f:File {id: $fileId})
		MERGE (f)-[:BELONGS_TO]->(p)`,
		map[string]any{
			"id": pkgID, "name": f.Package, "path": pkgPath,
			"repositoryId": f.Provenance.RepositoryID, "fileId": f.ID,
		})
	if err != nil {
		return fmt.Errorf("merging package %q: %w", f.Package, err)
	}
	return nil
}

// mergeSymbols upserts symbols in batches grouped by kind.
//
// Grouped by kind because each kind needs its own literal label in the MERGE;
// Cypher cannot parameterize a label portably, and one query per symbol would
// be far slower than one per kind.
func (w *Writer) mergeSymbols(ctx context.Context, tx neo4j.ManagedTransaction, f FileNode) error {
	byKind := map[parser.SymbolKind][]map[string]any{}
	for _, s := range f.Symbols {
		byKind[s.Kind] = append(byKind[s.Kind], map[string]any{
			"id":             s.ID,
			"kind":           string(s.Kind),
			"name":           s.Name,
			"qualifiedName":  s.QualifiedName,
			"signature":      s.Signature,
			"visibility":     s.Visibility,
			"namespace":      s.Namespace,
			"language":       string(s.Language),
			"description":    s.Documentation,
			"contentHash":    s.ContentHash,
			"structuralHash": s.StructuralHash,
			"parentSymbol":   s.ParentSymbol,
			"prov":           provenanceMap(s.Provenance),
		})
	}

	for kind, batch := range byKind {
		label := symbolLabel(kind)
		cypher := fmt.Sprintf(`
			UNWIND $symbols AS s
			MERGE (n:Symbol {id: s.id})
			SET n:%s,
			    n.kind           = s.kind,
			    n.name           = s.name,
			    n.qualifiedName  = s.qualifiedName,
			    n.signature      = s.signature,
			    n.visibility     = s.visibility,
			    n.namespace      = s.namespace,
			    n.language       = s.language,
			    n.description    = s.description,
			    n.contentHash    = s.contentHash,
			    n.structuralHash = s.structuralHash,
			    n.parentSymbol   = s.parentSymbol,
			    n.active         = true,
			    n += s.prov,
			    n.updatedAt      = datetime()
			WITH n
			MATCH (f:File {id: $fileId})
			MERGE (f)-[:DEFINES]->(n)`, label)

		if _, err := tx.Run(ctx, cypher, map[string]any{"symbols": batch, "fileId": f.ID}); err != nil {
			return fmt.Errorf("merging %s symbols for %q: %w", label, f.Path, err)
		}
	}

	// Nest symbols under their owning type: Struct CONTAINS Method (spec §11.5).
	var nested []map[string]any
	var renames []map[string]any
	for _, s := range f.Symbols {
		if s.ParentSymbol != "" {
			nested = append(nested, map[string]any{
				"childId": s.ID, "parentQN": s.ParentSymbol,
				"repositoryId": s.Provenance.RepositoryID,
			})
		}
		for _, prior := range s.PossiblyRenamedFrom {
			renames = append(renames, map[string]any{"fromId": prior, "toId": s.ID})
		}
	}

	if len(nested) > 0 {
		if _, err := tx.Run(ctx, `
			UNWIND $rows AS row
			MATCH (child:Symbol {id: row.childId})
			MATCH (parent:Symbol {repositoryId: row.repositoryId, qualifiedName: row.parentQN})
			MERGE (parent)-[:CONTAINS]->(child)`,
			map[string]any{"rows": nested}); err != nil {
			return fmt.Errorf("nesting symbols for %q: %w", f.Path, err)
		}
	}

	// Ambiguous renames are recorded, never merged (spec §12.6).
	if len(renames) > 0 {
		if _, err := tx.Run(ctx, `
			UNWIND $rows AS row
			MATCH (from:Symbol {id: row.fromId})
			MATCH (to:Symbol {id: row.toId})
			MERGE (from)-[r:POSSIBLY_RENAMED_TO]->(to)
			SET r.detectedAt = datetime()`,
			map[string]any{"rows": renames}); err != nil {
			return fmt.Errorf("recording possible renames for %q: %w", f.Path, err)
		}
	}
	return nil
}

func (w *Writer) mergeImports(ctx context.Context, tx neo4j.ManagedTransaction, f FileNode) error {
	if len(f.Imports) == 0 {
		return nil
	}
	rows := make([]map[string]any, 0, len(f.Imports))
	for _, im := range f.Imports {
		rows = append(rows, map[string]any{
			"path":  im.Path,
			"alias": im.Alias,
			"line":  im.Line,
			"id":    identity.PackageID(f.Provenance.RepositoryID, im.Path),
		})
	}

	// Imported packages may be external, so they are merged as Module nodes
	// keyed on import path rather than resolved to in-repo packages here.
	// Cross-repository resolution happens in the relationship pass (spec §16.3).
	_, err := tx.Run(ctx, `
		UNWIND $rows AS row
		MERGE (m:Module {id: row.id})
		SET m.path = row.path, m.name = row.path
		WITH m, row
		MATCH (f:File {id: $fileId})
		MERGE (f)-[r:IMPORTS]->(m)
		SET r.alias = row.alias, r.line = row.line`,
		map[string]any{"rows": rows, "fileId": f.ID})
	if err != nil {
		return fmt.Errorf("merging imports for %q: %w", f.Path, err)
	}
	return nil
}

// ApplyCalls writes call edges after all files are applied, so a call can
// resolve to a symbol defined in a file parsed later (spec §10.1's
// "reconnect cross-file relationships" stage).
func (w *Writer) ApplyCalls(ctx context.Context, repositoryID string, calls []CallEdge) error {
	if len(calls) == 0 {
		return nil
	}

	var resolved, unresolved []map[string]any
	for _, c := range calls {
		row := map[string]any{
			"fromId":           c.FromSymbolID,
			"toId":             c.ToSymbolID,
			"toName":           c.ToName,
			"resolution":       string(c.Resolution),
			"confidence":       c.Confidence,
			"resolutionMethod": c.ResolutionMethod,
			"sourceCommit":     c.Provenance.Commit,
			"line":             c.Provenance.StartLine,
		}
		if c.ToSymbolID != "" {
			resolved = append(resolved, row)
		} else {
			unresolved = append(unresolved, row)
		}
	}

	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		if len(resolved) > 0 {
			// Confidence and resolution ride on the edge so the UI can show an
			// uncertain edge as uncertain rather than as fact (spec §36.2).
			if _, err := tx.Run(ctx, `
				UNWIND $rows AS row
				MATCH (from:Symbol {id: row.fromId})
				MATCH (to:Symbol {id: row.toId})
				MERGE (from)-[r:CALLS]->(to)
				SET r.resolution       = row.resolution,
				    r.confidence       = row.confidence,
				    r.resolutionMethod = row.resolutionMethod,
				    r.sourceCommit     = row.sourceCommit,
				    r.line             = row.line,
				    r.lastVerifiedAt   = datetime()`,
				map[string]any{"rows": resolved}); err != nil {
				return fmt.Errorf("applying resolved calls: %w", err)
			}
		}

		// Unresolved calls are retained as properties on the caller rather than
		// as dangling edges: they are real evidence of a dependency, but there
		// is no node to point at (spec §11.6).
		if len(unresolved) > 0 {
			if _, err := tx.Run(ctx, `
				UNWIND $rows AS row
				MATCH (from:Symbol {id: row.fromId})
				SET from.unresolvedCalls =
					CASE WHEN from.unresolvedCalls IS NULL THEN [row.toName]
					     WHEN row.toName IN from.unresolvedCalls THEN from.unresolvedCalls
					     ELSE from.unresolvedCalls + row.toName END`,
				map[string]any{"rows": unresolved}); err != nil {
				return fmt.Errorf("recording unresolved calls: %w", err)
			}
		}
		return nil
	})
}

// ApplyImplements writes Struct/Class IMPLEMENTS Interface edges.
func (w *Writer) ApplyImplements(ctx context.Context, edges []ImplementsEdge) error {
	if len(edges) == 0 {
		return nil
	}
	rows := make([]map[string]any, 0, len(edges))
	for _, e := range edges {
		rows = append(rows, map[string]any{
			"symbolId": e.SymbolID, "interfaceId": e.InterfaceID,
			"confidence": e.Confidence, "method": e.Method,
		})
	}
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		_, err := tx.Run(ctx, `
			UNWIND $rows AS row
			MATCH (s:Symbol {id: row.symbolId})
			MATCH (i:Symbol {id: row.interfaceId})
			MERGE (s)-[r:IMPLEMENTS]->(i)
			SET r.confidence       = row.confidence,
			    r.resolutionMethod = row.method,
			    r.lastVerifiedAt   = datetime()`,
			map[string]any{"rows": rows})
		return err
	})
}

// MarkSymbolsRemoved deactivates symbols that no longer exist.
//
// Deactivated, not deleted: history relationships must survive so evolution
// views still work (spec §10.5).
func (w *Writer) MarkSymbolsRemoved(ctx context.Context, symbolIDs []string, commit string) error {
	if len(symbolIDs) == 0 {
		return nil
	}
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		_, err := tx.Run(ctx, `
			UNWIND $ids AS id
			MATCH (s:Symbol {id: id})
			SET s.active       = false,
			    s.status       = $status,
			    s.removedAt    = datetime(),
			    s.removedInCommit = $commit
			WITH s
			MATCH (f:File)-[d:DEFINES]->(s)
			DELETE d`,
			map[string]any{"ids": symbolIDs, "commit": commit, "status": StatusHistorical})
		return err
	})
}

// RepointFilePath moves an existing file node to a new path, preserving its
// logical identity across a rename (spec §10.6, §12.3).
//
// The previous path is retained as an alias so historical queries and old links
// still resolve (spec §12.7).
func (w *Writer) RepointFilePath(ctx context.Context, fileID, newPath, oldPath string) error {
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		_, err := tx.Run(ctx, `
			MATCH (f:File {id: $fileId})
			SET f.path = $newPath,
			    f.name = $newName,
			    f.aliases = CASE
			        WHEN f.aliases IS NULL THEN [$oldPath]
			        WHEN $oldPath IN f.aliases THEN f.aliases
			        ELSE f.aliases + $oldPath END,
			    f.renamedAt = datetime()
			WITH f
			// Detach from the old containing directory; the next ApplyFile
			// reattaches it under the new one.
			OPTIONAL MATCH (parent)-[c:CONTAINS]->(f)
			DELETE c`,
			map[string]any{
				"fileId": fileID, "newPath": newPath, "oldPath": oldPath,
				"newName": path.Base(newPath),
			})
		return err
	})
}

// MarkFileDeleted deactivates a file and its current structural edges (§10.5).
func (w *Writer) MarkFileDeleted(ctx context.Context, fileID, commit string) error {
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		_, err := tx.Run(ctx, `
			MATCH (f:File {id: $fileId})
			SET f.deleted = true, f.status = $status, f.deletedInCommit = $commit
			WITH f
			OPTIONAL MATCH (f)-[d:DEFINES]->(s:Symbol)
			SET s.active = false, s.status = $status
			DELETE d
			WITH f
			OPTIONAL MATCH (parent)-[c:CONTAINS]->(f)
			DELETE c`,
			map[string]any{"fileId": fileID, "commit": commit, "status": StatusHistorical})
		return err
	})
}

// ApplyCommit upserts a commit and links it to the repository (spec §17.1).
func (w *Writer) ApplyCommit(ctx context.Context, c CommitNode, changedFileIDs []string) error {
	return w.write(ctx, func(tx neo4j.ManagedTransaction) error {
		if _, err := tx.Run(ctx, `
			MERGE (c:Commit {id: $id})
			SET c.sha          = $sha,
			    c.message      = $message,
			    c.name         = $sha,
			    c.authorName   = $authorName,
			    c.authorEmail  = $authorEmail,
			    c.authoredAt   = $authoredAt,
			    c.committedAt  = $committedAt,
			    c.parentShas   = $parentShas,
			    c.repositoryId = $repositoryId
			WITH c
			MATCH (r:Repository {id: $repositoryId})
			MERGE (r)-[:HAS_COMMIT]->(c)
			WITH c
			MERGE (a:Author {id: $authorEmail})
			SET a.name = $authorName, a.email = $authorEmail
			MERGE (a)-[:AUTHORED]->(c)`,
			map[string]any{
				"id": c.ID, "sha": c.SHA, "message": c.Message,
				"authorName": c.AuthorName, "authorEmail": c.AuthorEmail,
				"authoredAt": c.AuthoredAt, "committedAt": c.CommittedAt,
				"parentShas": c.ParentSHAs, "repositoryId": c.RepositoryID,
			}); err != nil {
			return fmt.Errorf("merging commit %s: %w", c.SHA, err)
		}

		if len(changedFileIDs) > 0 {
			if _, err := tx.Run(ctx, `
				UNWIND $fileIds AS fid
				MATCH (c:Commit {id: $commitId})
				MATCH (f:File {id: fid})
				MERGE (c)-[:MODIFIES]->(f)`,
				map[string]any{"fileIds": changedFileIDs, "commitId": c.ID}); err != nil {
				return fmt.Errorf("linking commit %s to files: %w", c.SHA, err)
			}
		}
		return nil
	})
}

// write runs fn inside a managed write transaction with a bounded timeout.
func (w *Writer) write(ctx context.Context, fn func(tx neo4j.ManagedTransaction) error) error {
	session := w.graph.Session(ctx)
	defer func() { _ = session.Close(ctx) }()

	_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return nil, fn(tx)
	}, neo4j.WithTxTimeout(2*time.Minute))
	return err
}
