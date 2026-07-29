package retrieval

import (
	"context"
	"fmt"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"

	"github.com/john-jpet/petfolio/internal/store"
)

// GraphHit is one entity found by deterministic traversal.
type GraphHit struct {
	EntityID      string `json:"entity_id"`
	EntityType    string `json:"entity_type"`
	Name          string `json:"name"`
	QualifiedName string `json:"qualified_name"`
	Path          string `json:"path"`
	StartLine     int    `json:"start_line"`
	EndLine       int    `json:"end_line"`
	Commit        string `json:"source_commit"`
	Description   string `json:"description"`
	// Distance is hops from the seed entity; nearer is more relevant (§20.7).
	Distance int `json:"distance"`
	// Confidence is the provenance confidence carried by the entity or the
	// weakest edge on the path to it.
	Confidence float64 `json:"confidence"`
	// Relation names how this hit connects to the seed, for display and for
	// explaining why it was retrieved.
	Relation string `json:"relation"`
}

// GraphPath is a traversal path, surfaced so an answer can show its reasoning
// (spec §22.5 response includes graph_paths).
type GraphPath struct {
	From     string `json:"from"`
	Relation string `json:"relation"`
	To       string `json:"to"`
}

// Traverser runs the parameterized graph queries.
//
// Every query below is a fixed template with bound parameters. The LLM may
// choose an intent and supply entities, but it never authors Cypher — spec
// §20.5, and the reason the public API exposes projections rather than a query
// endpoint (§22.3).
type Traverser struct {
	graph *store.Neo4j
}

// NewTraverser constructs a Traverser.
func NewTraverser(g *store.Neo4j) *Traverser { return &Traverser{graph: g} }

// SeedSymbols resolves identifier mentions to symbol nodes by exact name,
// qualified name, or case-insensitive name match, in that order of preference.
func (t *Traverser) SeedSymbols(ctx context.Context, repositoryID string, names []string, limit int) ([]GraphHit, error) {
	if len(names) == 0 {
		return nil, nil
	}
	return t.query(ctx, `
		MATCH (s:Symbol {repositoryId: $repositoryId})
		WHERE coalesce(s.active, true)
		  AND (s.qualifiedName IN $names
		       OR s.name IN $names
		       OR toLower(s.name) IN [n IN $names | toLower(n)])
		RETURN s.id AS entityId, s.kind AS entityType, s.name AS name,
		       s.qualifiedName AS qualifiedName, s.path AS path,
		       s.startLine AS startLine, s.endLine AS endLine,
		       s.sourceCommit AS sourceCommit, s.description AS description,
		       coalesce(s.confidence, 1.0) AS confidence
		LIMIT $limit`,
		map[string]any{"repositoryId": repositoryID, "names": names, "limit": limit},
		0, "seed_symbol")
}

// SeedFiles resolves path mentions to file nodes, matching on exact path or
// suffix so "wal.go" finds "internal/wal/wal.go".
func (t *Traverser) SeedFiles(ctx context.Context, repositoryID string, paths []string, limit int) ([]GraphHit, error) {
	if len(paths) == 0 {
		return nil, nil
	}
	return t.query(ctx, `
		MATCH (f:File {repositoryId: $repositoryId})
		WHERE coalesce(f.deleted, false) = false
		  AND any(p IN $paths WHERE f.path = p OR f.path ENDS WITH ('/' + p))
		RETURN f.id AS entityId, 'file' AS entityType, f.name AS name,
		       f.path AS qualifiedName, f.path AS path,
		       0 AS startLine, 0 AS endLine,
		       f.sourceCommit AS sourceCommit, '' AS description,
		       1.0 AS confidence
		LIMIT $limit`,
		map[string]any{"repositoryId": repositoryID, "paths": paths, "limit": limit},
		0, "seed_file")
}

// ExpandSymbolNeighbourhood walks outward from seed symbols.
//
// This is the implementation_explanation template (spec §20.4): the callees and
// callers of a symbol, the file that defines it, and any documentation that
// describes it. Together those answer "how does X work" far better than the
// symbol alone.
func (t *Traverser) ExpandSymbolNeighbourhood(ctx context.Context, symbolIDs []string, limit int) ([]GraphHit, []GraphPath, error) {
	if len(symbolIDs) == 0 {
		return nil, nil, nil
	}

	hits, err := t.query(ctx, `
		MATCH (seed:Symbol) WHERE seed.id IN $ids
		CALL (seed) {
			// What the symbol calls — the mechanism of its behaviour.
			MATCH (seed)-[c:CALLS]->(callee:Symbol)
			WHERE coalesce(callee.active, true)
			RETURN callee AS n, 'calls' AS rel, coalesce(c.confidence, 0.5) AS conf
			UNION
			// What calls it — the context it operates in.
			MATCH (caller:Symbol)-[c:CALLS]->(seed)
			WHERE coalesce(caller.active, true)
			RETURN caller AS n, 'called_by' AS rel, coalesce(c.confidence, 0.5) AS conf
			UNION
			// Sibling symbols in the same file share its concern.
			MATCH (f:File)-[:DEFINES]->(seed)
			MATCH (f)-[:DEFINES]->(sibling:Symbol)
			WHERE sibling <> seed AND coalesce(sibling.active, true)
			RETURN sibling AS n, 'same_file' AS rel, 0.4 AS conf
		}
		RETURN DISTINCT n.id AS entityId, n.kind AS entityType, n.name AS name,
		       n.qualifiedName AS qualifiedName, n.path AS path,
		       n.startLine AS startLine, n.endLine AS endLine,
		       n.sourceCommit AS sourceCommit, n.description AS description,
		       conf AS confidence, rel AS relation
		LIMIT $limit`,
		map[string]any{"ids": symbolIDs, "limit": limit}, 1, "")
	if err != nil {
		return nil, nil, err
	}

	paths, err := t.paths(ctx, `
		MATCH (seed:Symbol)-[r:CALLS]->(target:Symbol)
		WHERE seed.id IN $ids AND coalesce(target.active, true)
		RETURN seed.qualifiedName AS from, type(r) AS rel, target.qualifiedName AS to
		LIMIT $limit`,
		map[string]any{"ids": symbolIDs, "limit": limit})
	if err != nil {
		return nil, nil, err
	}
	return hits, paths, nil
}

// DocumentationFor finds documentation chunks attached to given symbols or
// their containing packages.
func (t *Traverser) DocumentationFor(ctx context.Context, symbolIDs []string, limit int) ([]GraphHit, error) {
	if len(symbolIDs) == 0 {
		return nil, nil
	}
	return t.query(ctx, `
		MATCH (s:Symbol) WHERE s.id IN $ids
		CALL (s) {
			MATCH (s)-[:DOCUMENTED_BY]->(ch:DocumentationChunk)
			RETURN ch AS n, 'documents_symbol' AS rel
			UNION
			// Prose about the package a symbol lives in usually explains the
			// design the symbol participates in.
			MATCH (f:File)-[:DEFINES]->(s)
			MATCH (d:Directory)-[:CONTAINS]->(f)
			MATCH (ch:DocumentationChunk)-[:DESCRIBES_PACKAGE]->(d)
			RETURN ch AS n, 'describes_package' AS rel
		}
		RETURN DISTINCT n.id AS entityId, 'documentation_chunk' AS entityType,
		       n.headingPath AS name, n.headingPath AS qualifiedName,
		       n.path AS path, n.startLine AS startLine, n.endLine AS endLine,
		       n.sourceCommit AS sourceCommit, n.text AS description,
		       1.0 AS confidence, rel AS relation
		LIMIT $limit`,
		map[string]any{"ids": symbolIDs, "limit": limit}, 1, "")
}

// FileStructure returns the symbols a file defines, for file-seeded questions.
func (t *Traverser) FileStructure(ctx context.Context, fileIDs []string, limit int) ([]GraphHit, error) {
	if len(fileIDs) == 0 {
		return nil, nil
	}
	return t.query(ctx, `
		MATCH (f:File)-[:DEFINES]->(s:Symbol)
		WHERE f.id IN $ids AND coalesce(s.active, true)
		RETURN s.id AS entityId, s.kind AS entityType, s.name AS name,
		       s.qualifiedName AS qualifiedName, s.path AS path,
		       s.startLine AS startLine, s.endLine AS endLine,
		       s.sourceCommit AS sourceCommit, s.description AS description,
		       coalesce(s.confidence, 1.0) AS confidence
		ORDER BY s.startLine
		LIMIT $limit`,
		map[string]any{"ids": fileIDs, "limit": limit}, 1, "defined_in_file")
}

// ArchitectureOverview returns the package structure of a repository — the
// architecture_explanation template, grounded in real directories since
// Subsystem/Component inference is out of scope for version 1 (spec §35.1).
func (t *Traverser) ArchitectureOverview(ctx context.Context, repositoryID string, limit int) ([]GraphHit, error) {
	return t.query(ctx, `
		MATCH (d:Directory {repositoryId: $repositoryId})
		OPTIONAL MATCH (d)-[:CONTAINS]->(f:File)
		OPTIONAL MATCH (ch:DocumentationChunk)-[:DESCRIBES_PACKAGE]->(d)
		WITH d, count(DISTINCT f) AS fileCount, collect(DISTINCT ch.text)[0] AS doc
		WHERE fileCount > 0
		RETURN d.id AS entityId, 'directory' AS entityType, d.name AS name,
		       d.path AS qualifiedName, d.path AS path,
		       0 AS startLine, 0 AS endLine, '' AS sourceCommit,
		       coalesce(doc, '') AS description, 1.0 AS confidence
		ORDER BY fileCount DESC
		LIMIT $limit`,
		map[string]any{"repositoryId": repositoryID, "limit": limit}, 1, "package")
}

// CommitsTouching returns commits that modified the files a symbol lives in —
// the engineering_history template (spec §20.4).
func (t *Traverser) CommitsTouching(ctx context.Context, symbolIDs []string, limit int) ([]GraphHit, error) {
	if len(symbolIDs) == 0 {
		return nil, nil
	}
	return t.query(ctx, `
		MATCH (s:Symbol) WHERE s.id IN $ids
		MATCH (f:File)-[:DEFINES]->(s)
		MATCH (c:Commit)-[:MODIFIES]->(f)
		RETURN DISTINCT c.id AS entityId, 'commit' AS entityType, c.sha AS name,
		       c.sha AS qualifiedName, '' AS path,
		       0 AS startLine, 0 AS endLine, c.sha AS sourceCommit,
		       c.message AS description, 1.0 AS confidence
		ORDER BY c.committedAt DESC
		LIMIT $limit`,
		map[string]any{"ids": symbolIDs, "limit": limit}, 2, "modified_file")
}

// EntitiesByID hydrates arbitrary entity IDs — used to attach graph context to
// hits that came from the search index rather than from traversal.
func (t *Traverser) EntitiesByID(ctx context.Context, ids []string) (map[string]GraphHit, error) {
	if len(ids) == 0 {
		return map[string]GraphHit{}, nil
	}
	hits, err := t.query(ctx, `
		MATCH (n) WHERE n.id IN $ids
		RETURN n.id AS entityId,
		       CASE WHEN n:DocumentationChunk THEN 'documentation_chunk'
		            ELSE coalesce(n.kind, head(labels(n))) END AS entityType,
		       coalesce(n.name, n.headingPath, '') AS name,
		       // A documentation chunk's identity for citation purposes is its
		       // heading path ("PetDB > Tests"), not the file it happens to
		       // live in — every chunk in a README shares the latter.
		       coalesce(n.headingPath, n.qualifiedName, n.path, '') AS qualifiedName,
		       coalesce(n.path, '') AS path,
		       coalesce(n.startLine, 0) AS startLine,
		       coalesce(n.endLine, 0) AS endLine,
		       coalesce(n.sourceCommit, '') AS sourceCommit,
		       coalesce(n.description, n.text, '') AS description,
		       coalesce(n.confidence, 1.0) AS confidence`,
		map[string]any{"ids": ids}, 0, "search_hit")
	if err != nil {
		return nil, err
	}
	out := make(map[string]GraphHit, len(hits))
	for _, h := range hits {
		out[h.EntityID] = h
	}
	return out, nil
}

func (t *Traverser) query(ctx context.Context, cypher string, params map[string]any, distance int, defaultRelation string) ([]GraphHit, error) {
	// Read session: traversal serves user questions, which must never write
	// to the graph they are asking about.
	session := t.graph.ReadSession(ctx)
	defer func() { _ = session.Close(ctx) }()

	result, err := session.ExecuteRead(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		res, err := tx.Run(ctx, cypher, params)
		if err != nil {
			return nil, err
		}
		var hits []GraphHit
		for res.Next(ctx) {
			rec := res.Record()
			h := GraphHit{
				EntityID:      str(rec, "entityId"),
				EntityType:    str(rec, "entityType"),
				Name:          str(rec, "name"),
				QualifiedName: str(rec, "qualifiedName"),
				Path:          str(rec, "path"),
				StartLine:     int(num(rec, "startLine")),
				EndLine:       int(num(rec, "endLine")),
				Commit:        str(rec, "sourceCommit"),
				Description:   str(rec, "description"),
				Distance:      distance,
				Confidence:    flt(rec, "confidence"),
				Relation:      defaultRelation,
			}
			if rel := str(rec, "relation"); rel != "" {
				h.Relation = rel
			}
			hits = append(hits, h)
		}
		return hits, res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("graph traversal: %w", err)
	}
	if hits, ok := result.([]GraphHit); ok {
		return hits, nil
	}
	return nil, nil
}

func (t *Traverser) paths(ctx context.Context, cypher string, params map[string]any) ([]GraphPath, error) {
	session := t.graph.ReadSession(ctx)
	defer func() { _ = session.Close(ctx) }()

	result, err := session.ExecuteRead(ctx, func(tx neo4j.ManagedTransaction) (any, error) {
		res, err := tx.Run(ctx, cypher, params)
		if err != nil {
			return nil, err
		}
		var paths []GraphPath
		for res.Next(ctx) {
			rec := res.Record()
			paths = append(paths, GraphPath{
				From:     str(rec, "from"),
				Relation: str(rec, "rel"),
				To:       str(rec, "to"),
			})
		}
		return paths, res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("graph path query: %w", err)
	}
	if paths, ok := result.([]GraphPath); ok {
		return paths, nil
	}
	return nil, nil
}

func str(rec *neo4j.Record, key string) string {
	v, ok := rec.Get(key)
	if !ok || v == nil {
		return ""
	}
	s, _ := v.(string)
	return s
}

func num(rec *neo4j.Record, key string) int64 {
	v, ok := rec.Get(key)
	if !ok || v == nil {
		return 0
	}
	n, _ := v.(int64)
	return n
}

func flt(rec *neo4j.Record, key string) float64 {
	v, ok := rec.Get(key)
	if !ok || v == nil {
		return 1.0
	}
	switch n := v.(type) {
	case float64:
		return n
	case int64:
		return float64(n)
	}
	return 1.0
}
