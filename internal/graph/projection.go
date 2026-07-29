package graph

import (
	"context"
	"fmt"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// ProjectionNode is a node in a frontend graph view (spec §24.1).
type ProjectionNode struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Type  string `json:"type"`
	Path  string `json:"path,omitempty"`
	// Confidence and Inferred drive visual encoding. Spec §24.4 requires these
	// to be communicated without relying on colour alone, so they are exposed
	// as data rather than baked into a style.
	Confidence float64 `json:"confidence"`
	Inferred   bool    `json:"inferred"`
	Stale      bool    `json:"stale"`
	// Size is a rendering hint (e.g. symbol count for a package).
	Size int `json:"size,omitempty"`
	// Parent makes this a compound child: the renderer nests it inside the
	// named node, so children stay with their parent under any layout.
	Parent string `json:"parent,omitempty"`
	// Language is carried for per-language styling and filtering.
	Language string `json:"language,omitempty"`
}

// ProjectionEdge is a relationship in a view.
type ProjectionEdge struct {
	ID         string  `json:"id"`
	Source     string  `json:"source"`
	Target     string  `json:"target"`
	Type       string  `json:"type"`
	Confidence float64 `json:"confidence"`
	// Resolution distinguishes exact from probable edges so the UI can avoid
	// presenting an uncertain edge as fact (spec §36.2).
	Resolution string `json:"resolution,omitempty"`
}

// Projection is a bounded subgraph for rendering.
type Projection struct {
	Nodes []ProjectionNode `json:"nodes"`
	Edges []ProjectionEdge `json:"edges"`
	// Truncated reports that the node cap was hit, so the UI can offer
	// progressive expansion rather than silently showing a partial graph
	// (spec §24.3).
	Truncated bool   `json:"truncated"`
	RootID    string `json:"root_id,omitempty"`
}

// allowedExpansions is the relationship allowlist for neighbour expansion
// (spec §24.1). Arbitrary traversal is not exposed.
var allowedExpansions = map[string]bool{
	"CONTAINS":          true,
	"DEFINES":           true,
	"CALLS":             true,
	"IMPLEMENTS":        true,
	"IMPORTS":           true,
	"BELONGS_TO":        true,
	"DOCUMENTED_BY":     true,
	"DOCUMENTS":         true,
	"DESCRIBES_PACKAGE": true,
	"HAS_DOCUMENT":      true,
	"MODIFIES":          true,
}

// PortfolioProjection returns the repository-and-package overview — the top of
// the progressive-expansion hierarchy in spec §24.3.
func (r *Reader) PortfolioProjection(ctx context.Context, repositoryID string, nodeLimit int) (*Projection, error) {
	if nodeLimit <= 0 {
		nodeLimit = 60
	}
	proj := &Projection{Nodes: []ProjectionNode{}, Edges: []ProjectionEdge{}}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (repo:Repository {id: $repositoryId})
			OPTIONAL MATCH (repo)-[:CONTAINS*1..2]->(d:Directory)
			OPTIONAL MATCH (d)-[:CONTAINS]->(f:File)
			OPTIONAL MATCH (f)-[:DEFINES]->(s:Symbol)
			WHERE coalesce(s.active, true)
			WITH repo, d, count(DISTINCT f) AS files, count(DISTINCT s) AS symbols
			RETURN repo.id AS repoId, repo.qualifiedName AS repoName,
			       d.id AS dirId, d.path AS dirPath, d.name AS dirName,
			       files, symbols
			ORDER BY symbols DESC
			LIMIT $limit`,
			map[string]any{"repositoryId": repositoryID, "limit": nodeLimit})
		if err != nil {
			return err
		}

		rootAdded := false
		for res.Next(ctx) {
			rec := res.Record()
			if !rootAdded {
				proj.RootID = strVal(rec, "repoId")
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID:         proj.RootID,
					Label:      strVal(rec, "repoName"),
					Type:       "repository",
					Confidence: 1.0,
				})
				rootAdded = true
			}
			dirID := strVal(rec, "dirId")
			if dirID == "" {
				continue
			}
			proj.Nodes = append(proj.Nodes, ProjectionNode{
				ID:         dirID,
				Label:      strVal(rec, "dirPath"),
				Type:       "package",
				Path:       strVal(rec, "dirPath"),
				Confidence: 1.0,
				Size:       int(intVal(rec, "symbols")),
			})
			proj.Edges = append(proj.Edges, ProjectionEdge{
				ID:         proj.RootID + "->" + dirID,
				Source:     proj.RootID,
				Target:     dirID,
				Type:       "CONTAINS",
				Confidence: 1.0,
			})
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("building portfolio projection: %w", err)
	}
	proj.Truncated = len(proj.Nodes) >= nodeLimit
	return proj, nil
}

// CodeProjection returns a file's symbols and the calls among them — the
// code view of spec §23.3.
func (r *Reader) CodeProjection(ctx context.Context, fileID string, nodeLimit int) (*Projection, error) {
	if nodeLimit <= 0 {
		nodeLimit = 80
	}
	proj := &Projection{Nodes: []ProjectionNode{}, Edges: []ProjectionEdge{}, RootID: fileID}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (f:File {id: $fileId})
			OPTIONAL MATCH (f)-[:DEFINES]->(s:Symbol)
			WHERE coalesce(s.active, true)
			RETURN f.id AS fileId, f.path AS filePath,
			       s.id AS symbolId, s.name AS symbolName, s.kind AS kind,
			       s.qualifiedName AS qualifiedName,
			       coalesce(s.confidence, 1.0) AS confidence,
			       s.startLine AS startLine
			ORDER BY s.startLine
			LIMIT $limit`,
			map[string]any{"fileId": fileID, "limit": nodeLimit})
		if err != nil {
			return err
		}

		fileAdded := false
		for res.Next(ctx) {
			rec := res.Record()
			if !fileAdded {
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID:         strVal(rec, "fileId"),
					Label:      strVal(rec, "filePath"),
					Type:       "file",
					Path:       strVal(rec, "filePath"),
					Confidence: 1.0,
				})
				fileAdded = true
			}
			symID := strVal(rec, "symbolId")
			if symID == "" {
				continue
			}
			proj.Nodes = append(proj.Nodes, ProjectionNode{
				ID:         symID,
				Label:      strVal(rec, "symbolName"),
				Type:       strVal(rec, "kind"),
				Path:       strVal(rec, "qualifiedName"),
				Confidence: fltVal(rec, "confidence"),
			})
			proj.Edges = append(proj.Edges, ProjectionEdge{
				ID:         fileID + "->" + symID,
				Source:     fileID,
				Target:     symID,
				Type:       "DEFINES",
				Confidence: 1.0,
			})
		}
		if err := res.Err(); err != nil {
			return err
		}

		// Calls among the symbols in this file, so the view shows internal flow.
		callRes, err := tx.Run(ctx, `
			MATCH (f:File {id: $fileId})-[:DEFINES]->(a:Symbol)
			MATCH (a)-[c:CALLS]->(b:Symbol)
			MATCH (f)-[:DEFINES]->(b)
			RETURN a.id AS source, b.id AS target,
			       coalesce(c.confidence, 0.5) AS confidence,
			       coalesce(c.resolution, 'probable') AS resolution`,
			map[string]any{"fileId": fileID})
		if err != nil {
			return err
		}
		for callRes.Next(ctx) {
			rec := callRes.Record()
			src, dst := strVal(rec, "source"), strVal(rec, "target")
			proj.Edges = append(proj.Edges, ProjectionEdge{
				ID:         src + "-CALLS->" + dst,
				Source:     src,
				Target:     dst,
				Type:       "CALLS",
				Confidence: fltVal(rec, "confidence"),
				Resolution: strVal(rec, "resolution"),
			})
		}
		return callRes.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("building code projection: %w", err)
	}
	proj.Truncated = len(proj.Nodes) >= nodeLimit
	return proj, nil
}

// Neighbors expands one entity by the allowlisted relationships (spec §22.3).
func (r *Reader) Neighbors(ctx context.Context, entityID string, depth, nodeLimit int) (*Projection, error) {
	if depth < 1 || depth > 3 {
		depth = 1 // bounded: unrestricted depth is how a projection becomes the whole graph
	}
	if nodeLimit <= 0 || nodeLimit > 300 {
		nodeLimit = 80
	}
	proj := &Projection{Nodes: []ProjectionNode{}, Edges: []ProjectionEdge{}, RootID: entityID}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		// Depth is interpolated because Cypher cannot parameterize a variable-
		// length bound; it is clamped to 1-3 above and never user-supplied text.
		cypher := fmt.Sprintf(`
			MATCH (root {id: $entityId})
			OPTIONAL MATCH path = (root)-[rels*1..%d]-(n)
			WHERE all(r IN rels WHERE type(r) IN $allowed)
			WITH root, n, rels
			LIMIT $limit
			RETURN root.id AS rootId,
			       coalesce(root.name, root.qualifiedName, root.path, '') AS rootLabel,
			       coalesce(root.kind, head(labels(root))) AS rootType,
			       n.id AS nodeId,
			       coalesce(n.name, n.headingPath, n.path, '') AS nodeLabel,
			       coalesce(n.kind, head(labels(n))) AS nodeType,
			       coalesce(n.path, '') AS nodePath,
			       coalesce(n.confidence, 1.0) AS nodeConfidence,
			       [r IN rels | {type: type(r), source: startNode(r).id, target: endNode(r).id,
			                     confidence: coalesce(r.confidence, 1.0),
			                     resolution: coalesce(r.resolution, '')}] AS relInfo`, depth)

		res, err := tx.Run(ctx, cypher, map[string]any{
			"entityId": entityID,
			"allowed":  allowedRelationshipList(),
			"limit":    nodeLimit,
		})
		if err != nil {
			return err
		}

		seenNodes := map[string]bool{}
		seenEdges := map[string]bool{}
		rootAdded := false

		for res.Next(ctx) {
			rec := res.Record()
			if !rootAdded {
				id := strVal(rec, "rootId")
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID: id, Label: strVal(rec, "rootLabel"),
					Type: strVal(rec, "rootType"), Confidence: 1.0,
				})
				seenNodes[id] = true
				rootAdded = true
			}

			if id := strVal(rec, "nodeId"); id != "" && !seenNodes[id] {
				seenNodes[id] = true
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID: id, Label: strVal(rec, "nodeLabel"),
					Type: strVal(rec, "nodeType"), Path: strVal(rec, "nodePath"),
					Confidence: fltVal(rec, "nodeConfidence"),
				})
			}

			if rels, ok := rec.Get("relInfo"); ok && rels != nil {
				if list, ok := rels.([]any); ok {
					for _, item := range list {
						m, ok := item.(map[string]any)
						if !ok {
							continue
						}
						src, _ := m["source"].(string)
						dst, _ := m["target"].(string)
						typ, _ := m["type"].(string)
						key := src + "-" + typ + "->" + dst
						if src == "" || dst == "" || seenEdges[key] {
							continue
						}
						seenEdges[key] = true
						conf := 1.0
						if c, ok := m["confidence"].(float64); ok {
							conf = c
						}
						resolution, _ := m["resolution"].(string)
						proj.Edges = append(proj.Edges, ProjectionEdge{
							ID: key, Source: src, Target: dst, Type: typ,
							Confidence: conf, Resolution: resolution,
						})
					}
				}
			}
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("expanding neighbors of %s: %w", entityID, err)
	}
	proj.Truncated = len(proj.Nodes) >= nodeLimit
	return proj, nil
}

// EntityDetail is the full record for one entity (spec §22.3).
type EntityDetail struct {
	ID            string  `json:"id"`
	Type          string  `json:"type"`
	Name          string  `json:"name"`
	QualifiedName string  `json:"qualified_name,omitempty"`
	Signature     string  `json:"signature,omitempty"`
	Description   string  `json:"description,omitempty"`
	Path          string  `json:"path,omitempty"`
	StartLine     int     `json:"start_line,omitempty"`
	EndLine       int     `json:"end_line,omitempty"`
	Commit        string  `json:"source_commit,omitempty"`
	Language      string  `json:"language,omitempty"`
	Visibility    string  `json:"visibility,omitempty"`
	Confidence    float64 `json:"confidence"`
	Extractor     string  `json:"extractor,omitempty"`
	ParserVersion string  `json:"parser_version,omitempty"`
}

// Entity fetches one entity by ID.
func (r *Reader) Entity(ctx context.Context, entityID string) (*EntityDetail, error) {
	var detail *EntityDetail
	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (n {id: $id})
			RETURN n.id AS id,
			       coalesce(n.kind, head(labels(n))) AS type,
			       coalesce(n.name, n.headingPath, n.path, '') AS name,
			       coalesce(n.qualifiedName, '') AS qualifiedName,
			       coalesce(n.signature, '') AS signature,
			       coalesce(n.description, n.text, '') AS description,
			       coalesce(n.path, '') AS path,
			       coalesce(n.startLine, 0) AS startLine,
			       coalesce(n.endLine, 0) AS endLine,
			       coalesce(n.sourceCommit, '') AS sourceCommit,
			       coalesce(n.language, '') AS language,
			       coalesce(n.visibility, '') AS visibility,
			       coalesce(n.confidence, 1.0) AS confidence,
			       coalesce(n.extractor, '') AS extractor,
			       coalesce(n.parserVersion, '') AS parserVersion
			LIMIT 1`, map[string]any{"id": entityID})
		if err != nil {
			return err
		}
		if !res.Next(ctx) {
			return res.Err()
		}
		rec := res.Record()
		detail = &EntityDetail{
			ID: strVal(rec, "id"), Type: strVal(rec, "type"), Name: strVal(rec, "name"),
			QualifiedName: strVal(rec, "qualifiedName"), Signature: strVal(rec, "signature"),
			Description: strVal(rec, "description"), Path: strVal(rec, "path"),
			StartLine: int(intVal(rec, "startLine")), EndLine: int(intVal(rec, "endLine")),
			Commit: strVal(rec, "sourceCommit"), Language: strVal(rec, "language"),
			Visibility: strVal(rec, "visibility"), Confidence: fltVal(rec, "confidence"),
			Extractor: strVal(rec, "extractor"), ParserVersion: strVal(rec, "parserVersion"),
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("fetching entity %s: %w", entityID, err)
	}
	return detail, nil
}

func allowedRelationshipList() []string {
	out := make([]string, 0, len(allowedExpansions))
	for rel := range allowedExpansions {
		out = append(out, rel)
	}
	return out
}

func fltVal(rec *neo4j.Record, key string) float64 {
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
