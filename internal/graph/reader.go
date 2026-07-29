package graph

import (
	"context"
	"fmt"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/john-jpet/petfolio/internal/identity"
	"github.com/john-jpet/petfolio/internal/parser"
	"github.com/john-jpet/petfolio/internal/store"
)

// Reader queries the graph.
type Reader struct {
	graph *store.Neo4j
}

// NewReader constructs a Reader.
func NewReader(g *store.Neo4j) *Reader { return &Reader{graph: g} }

// LoadFileSymbols returns the active symbols currently attached to a file.
// This is the "prior state" the entity resolver matches against (spec §12.5).
func (r *Reader) LoadFileSymbols(ctx context.Context, fileID string) ([]identity.ExistingSymbol, error) {
	var out []identity.ExistingSymbol
	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (f:File {id: $fileId})-[:DEFINES]->(s:Symbol)
			WHERE coalesce(s.active, true)
			RETURN s.id            AS id,
			       s.name          AS name,
			       s.qualifiedName AS qualifiedName,
			       s.signature     AS signature,
			       s.kind          AS kind,
			       s.namespace     AS namespace,
			       s.contentHash   AS contentHash,
			       s.structuralHash AS structuralHash,
			       s.description   AS description`,
			map[string]any{"fileId": fileID})
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			out = append(out, identity.ExistingSymbol{
				ID:             strVal(rec, "id"),
				Name:           strVal(rec, "name"),
				QualifiedName:  strVal(rec, "qualifiedName"),
				Signature:      strVal(rec, "signature"),
				Kind:           parser.SymbolKind(strVal(rec, "kind")),
				Namespace:      strVal(rec, "namespace"),
				FileID:         fileID,
				ContentHash:    strVal(rec, "contentHash"),
				StructuralHash: strVal(rec, "structuralHash"),
				Documentation:  strVal(rec, "description"),
			})
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("loading symbols for file %s: %w", fileID, err)
	}
	return out, nil
}

// FileByPath looks up a file node by repository and path. Used to discover a
// file's existing logical identity before reparsing it.
func (r *Reader) FileByPath(ctx context.Context, repositoryID, filePath string) (id, logicalID, contentHash string, found bool, err error) {
	err = r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, rerr := tx.Run(ctx, `
			MATCH (f:File {repositoryId: $repositoryId, path: $path})
			WHERE coalesce(f.deleted, false) = false
			RETURN f.id AS id, f.logicalId AS logicalId, f.contentHash AS contentHash
			LIMIT 1`,
			map[string]any{"repositoryId": repositoryID, "path": filePath})
		if rerr != nil {
			return rerr
		}
		if res.Next(ctx) {
			rec := res.Record()
			id = strVal(rec, "id")
			logicalID = strVal(rec, "logicalId")
			contentHash = strVal(rec, "contentHash")
			found = true
		}
		return res.Err()
	})
	return id, logicalID, contentHash, found, err
}

// SymbolIDsByQualifiedName maps qualified names to symbol IDs for a repository.
// The call-resolution pass uses this to turn parser-level names into graph edges.
func (r *Reader) SymbolIDsByQualifiedName(ctx context.Context, repositoryID string) (map[string]string, error) {
	out := map[string]string{}
	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (s:Symbol {repositoryId: $repositoryId})
			WHERE coalesce(s.active, true)
			RETURN s.qualifiedName AS qn, s.id AS id`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			if qn := strVal(rec, "qn"); qn != "" {
				out[qn] = strVal(rec, "id")
			}
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("loading symbol index for %s: %w", repositoryID, err)
	}
	return out, nil
}

// RepositoryStats summarizes a repository's subgraph, for the metrics surface
// (spec §30.2) and for verifying an index actually landed.
type RepositoryStats struct {
	Files         int64            `json:"files"`
	Directories   int64            `json:"directories"`
	Symbols       int64            `json:"symbols"`
	SymbolsByKind map[string]int64 `json:"symbols_by_kind"`
	Calls         int64            `json:"calls"`
	Commits       int64            `json:"commits"`
}

// RepositoryStats counts the entities attached to a repository.
func (r *Reader) RepositoryStats(ctx context.Context, repositoryID string) (*RepositoryStats, error) {
	stats := &RepositoryStats{SymbolsByKind: map[string]int64{}}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (f:File {repositoryId: $repositoryId})
			WHERE coalesce(f.deleted, false) = false
			RETURN count(f) AS c`, map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		if rec, err := res.Single(ctx); err == nil {
			stats.Files = intVal(rec, "c")
		}

		res, err = tx.Run(ctx, `
			MATCH (d:Directory {repositoryId: $repositoryId}) RETURN count(d) AS c`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		if rec, err := res.Single(ctx); err == nil {
			stats.Directories = intVal(rec, "c")
		}

		res, err = tx.Run(ctx, `
			MATCH (s:Symbol {repositoryId: $repositoryId})
			WHERE coalesce(s.active, true)
			RETURN s.kind AS kind, count(s) AS c`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			kind := strVal(rec, "kind")
			n := intVal(rec, "c")
			stats.SymbolsByKind[kind] = n
			stats.Symbols += n
		}
		if err := res.Err(); err != nil {
			return err
		}

		res, err = tx.Run(ctx, `
			MATCH (a:Symbol {repositoryId: $repositoryId})-[c:CALLS]->() RETURN count(c) AS c`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		if rec, err := res.Single(ctx); err == nil {
			stats.Calls = intVal(rec, "c")
		}

		res, err = tx.Run(ctx, `
			MATCH (c:Commit {repositoryId: $repositoryId}) RETURN count(c) AS c`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		if rec, err := res.Single(ctx); err == nil {
			stats.Commits = intVal(rec, "c")
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("computing stats for %s: %w", repositoryID, err)
	}
	return stats, nil
}

// DeleteRepositoryGraph removes a repository's entire subgraph. Used by full
// rebuilds (spec §9.8), which must start from a clean slate.
func (r *Reader) DeleteRepositoryGraph(ctx context.Context, repositoryID string) error {
	session := r.graph.Session(ctx)
	defer func() { _ = session.Close(ctx) }()

	_, err := session.ExecuteWrite(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		// Batched so a large repository does not build one enormous transaction.
		//
		// The Repository node has to be matched by `id`: it is the one node in
		// its own subgraph that carries no repositoryId, so matching on that
		// property alone leaves the root behind. A rebuild hides the omission by
		// merging the node straight back, but a deregistration leaves an orphan
		// repository in the graph with no registry row to reach it.
		for {
			res, err := tx.Run(ctx, `
				MATCH (n)
				WHERE n.repositoryId = $repositoryId OR n.id = $repositoryId
				WITH n LIMIT 10000
				DETACH DELETE n
				RETURN count(n) AS deleted`,
				map[string]any{"repositoryId": repositoryID})
			if err != nil {
				return nil, err
			}
			rec, err := res.Single(ctx)
			if err != nil {
				return nil, err
			}
			if intVal(rec, "deleted") == 0 {
				return nil, nil
			}
		}
	})
	if err != nil {
		return fmt.Errorf("deleting graph for %s: %w", repositoryID, err)
	}
	return nil
}

func (r *Reader) read(ctx context.Context, fn func(tx neo4j.ManagedTransaction) error) error {
	// A read session, so the access mode is enforced by Neo4j rather than by
	// every caller remembering to use ExecuteRead.
	session := r.graph.ReadSession(ctx)
	defer func() { _ = session.Close(ctx) }()

	_, err := session.ExecuteRead(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		return nil, fn(tx)
	})
	return err
}

func strVal(rec *neo4j.Record, key string) string {
	v, ok := rec.Get(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func intVal(rec *neo4j.Record, key string) int64 {
	v, ok := rec.Get(key)
	if !ok || v == nil {
		return 0
	}
	n, _ := v.(int64)
	return n
}
