package graph

import (
	"context"
	"fmt"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// TopologyOptions bounds a full-graph render.
type TopologyOptions struct {
	// RepositoryID scopes to one repository; empty means every repository.
	RepositoryID string
	// IncludeSymbols pulls in the symbol layer. Without it the result is the
	// repository/directory/file skeleton, which stays readable at any size.
	IncludeSymbols bool
	// IncludeDocs pulls in the documentation layer: documents, their sections
	// and chunks, plus the packages those docs describe.
	IncludeDocs bool
	// IncludeExternal pulls in imported modules that live outside the indexed
	// repositories. They have no parent — they are dependencies, not contents.
	IncludeExternal bool
	// MaxNodes caps the result. Exceeding it sets Truncated rather than
	// returning a partial graph silently.
	MaxNodes int
}

func (o *TopologyOptions) applyDefaults() {
	if o.MaxNodes <= 0 {
		o.MaxNodes = 4000
	}
}

// Topology returns the whole scoped subgraph with parent references for
// compound rendering.
//
// Parent assignment is what makes the visualization legible: files nest inside
// their directory and symbols inside their file, so a layout engine keeps
// children with their parent instead of scattering thousands of peers across
// the canvas.
func (r *Reader) Topology(ctx context.Context, opts TopologyOptions) (*Projection, error) {
	opts.applyDefaults()

	proj := &Projection{Nodes: []ProjectionNode{}, Edges: []ProjectionEdge{}}
	seen := map[string]bool{}

	params := map[string]any{"limit": opts.MaxNodes}
	repoFilter := ""
	if opts.RepositoryID != "" {
		repoFilter = " WHERE repo.id = $repositoryId"
		params["repositoryId"] = opts.RepositoryID
	}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		// --- Repositories ---
		res, err := tx.Run(ctx, `MATCH (repo:Repository)`+repoFilter+`
			RETURN repo.id AS id, repo.qualifiedName AS label`, params)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			id := strVal(rec, "id")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			proj.Nodes = append(proj.Nodes, ProjectionNode{
				ID: id, Label: strVal(rec, "label"), Type: "repository", Confidence: 1.0,
			})
		}
		if err := res.Err(); err != nil {
			return err
		}

		// --- Directories, parented to their containing directory or repo ---
		dirFilter := ""
		if opts.RepositoryID != "" {
			dirFilter = " WHERE d.repositoryId = $repositoryId"
		}
		res, err = tx.Run(ctx, `
			MATCH (d:Directory)`+dirFilter+`
			OPTIONAL MATCH (parent)-[:CONTAINS]->(d)
			WHERE parent:Directory OR parent:Repository
			RETURN d.id AS id, d.path AS label, d.repositoryId AS repoId,
			       head(collect(parent.id)) AS parentId
			LIMIT $limit`, params)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			id := strVal(rec, "id")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			parent := strVal(rec, "parentId")
			if parent == "" {
				parent = strVal(rec, "repoId")
			}
			proj.Nodes = append(proj.Nodes, ProjectionNode{
				ID: id, Label: strVal(rec, "label"), Type: "directory",
				Parent: parent, Confidence: 1.0,
			})
		}
		if err := res.Err(); err != nil {
			return err
		}

		// --- Files, parented to their directory (or the repo at root) ---
		fileFilter := "WHERE coalesce(f.deleted, false) = false"
		if opts.RepositoryID != "" {
			fileFilter += " AND f.repositoryId = $repositoryId"
		}
		res, err = tx.Run(ctx, `
			MATCH (f:File) `+fileFilter+`
			OPTIONAL MATCH (parent)-[:CONTAINS]->(f)
			WHERE parent:Directory OR parent:Repository
			RETURN f.id AS id, f.name AS label, f.path AS path,
			       f.language AS language, f.repositoryId AS repoId,
			       head(collect(parent.id)) AS parentId
			LIMIT $limit`, params)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			id := strVal(rec, "id")
			if id == "" || seen[id] {
				continue
			}
			seen[id] = true
			parent := strVal(rec, "parentId")
			if parent == "" {
				parent = strVal(rec, "repoId")
			}
			proj.Nodes = append(proj.Nodes, ProjectionNode{
				ID: id, Label: strVal(rec, "label"), Type: "file",
				Path: strVal(rec, "path"), Parent: parent,
				Language: strVal(rec, "language"), Confidence: 1.0,
			})
		}
		if err := res.Err(); err != nil {
			return err
		}

		if opts.IncludeSymbols && len(proj.Nodes) < opts.MaxNodes {
			symFilter := "WHERE coalesce(s.active, true)"
			if opts.RepositoryID != "" {
				symFilter += " AND s.repositoryId = $repositoryId"
			}
			res, err = tx.Run(ctx, `
				MATCH (f:File)-[:DEFINES]->(s:Symbol) `+symFilter+`
				RETURN s.id AS id, s.name AS label, s.kind AS kind,
				       s.qualifiedName AS qn, coalesce(s.confidence, 1.0) AS confidence,
				       f.id AS parentId
				LIMIT $limit`, params)
			if err != nil {
				return err
			}
			for res.Next(ctx) {
				rec := res.Record()
				id := strVal(rec, "id")
				if id == "" || seen[id] {
					continue
				}
				if len(proj.Nodes) >= opts.MaxNodes {
					proj.Truncated = true
					break
				}
				seen[id] = true
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID: id, Label: strVal(rec, "label"), Type: strVal(rec, "kind"),
					Path: strVal(rec, "qn"), Parent: strVal(rec, "parentId"),
					Confidence: fltVal(rec, "confidence"),
				})
			}
			if err := res.Err(); err != nil {
				return err
			}
		}

		if opts.IncludeDocs && len(proj.Nodes) < opts.MaxNodes {
			// Packages sit beside the directory they correspond to rather than
			// containing the files: a file already nests in its directory, and a
			// node can have only one compound parent.
			pkgFilter := ""
			if opts.RepositoryID != "" {
				pkgFilter = " WHERE p.repositoryId = $repositoryId"
			}
			res, err = tx.Run(ctx, `
				MATCH (p:Package)`+pkgFilter+`
				OPTIONAL MATCH (d:Directory)
				WHERE d.repositoryId = p.repositoryId AND d.path = p.path
				RETURN p.id AS id, p.name AS label, p.path AS path,
				       p.repositoryId AS repoId, head(collect(d.id)) AS parentId
				LIMIT $limit`, params)
			if err != nil {
				return err
			}
			for res.Next(ctx) {
				rec := res.Record()
				id := strVal(rec, "id")
				if id == "" || seen[id] {
					continue
				}
				seen[id] = true
				parent := strVal(rec, "parentId")
				if parent == "" {
					parent = strVal(rec, "repoId")
				}
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID: id, Label: strVal(rec, "label"), Type: "package",
					Path: strVal(rec, "path"), Parent: parent, Confidence: 1.0,
				})
			}
			if err := res.Err(); err != nil {
				return err
			}

			// Documents, sections and chunks nest in that order, so a README
			// renders as a labelled box of its own headings.
			docLayers := []struct {
				cypher    string
				nodeType  string
				labelProp string
			}{
				{`MATCH (f:File)-[:HAS_DOCUMENT]->(n:Document) %s
				  RETURN n.id AS id, coalesce(n.title, n.name) AS label,
				         n.path AS path, f.id AS parentId LIMIT $limit`, "document", ""},
				{`MATCH (d:Document)-[:CONTAINS]->(n:DocumentSection) %s
				  RETURN n.id AS id, coalesce(n.title, n.name) AS label,
				         n.headingPath AS path, d.id AS parentId LIMIT $limit`, "document_section", ""},
				{`MATCH (s:DocumentSection)-[:CONTAINS]->(n:DocumentationChunk) %s
				  RETURN n.id AS id, coalesce(n.headingPath, n.path) AS label,
				         n.path AS path, s.id AS parentId LIMIT $limit`, "documentation_chunk", ""},
			}
			for _, layer := range docLayers {
				where := ""
				if opts.RepositoryID != "" {
					where = "WHERE n.repositoryId = $repositoryId"
				}
				res, err = tx.Run(ctx, fmt.Sprintf(layer.cypher, where), params)
				if err != nil {
					return err
				}
				for res.Next(ctx) {
					rec := res.Record()
					id := strVal(rec, "id")
					if id == "" || seen[id] {
						continue
					}
					if len(proj.Nodes) >= opts.MaxNodes {
						proj.Truncated = true
						break
					}
					seen[id] = true
					proj.Nodes = append(proj.Nodes, ProjectionNode{
						ID: id, Label: strVal(rec, "label"), Type: layer.nodeType,
						Path: strVal(rec, "path"), Parent: strVal(rec, "parentId"),
						Confidence: 1.0,
					})
				}
				if err := res.Err(); err != nil {
					return err
				}
			}
		}

		if opts.IncludeExternal && len(proj.Nodes) < opts.MaxNodes {
			// Modules are import targets outside the indexed repositories, so
			// they carry no repositoryId and cannot be scoped by one. Under a
			// repository scope, only those actually imported by it are pulled in.
			modQuery := `MATCH (m:Module) RETURN m.id AS id, m.name AS label,
			             m.path AS path LIMIT $limit`
			if opts.RepositoryID != "" {
				modQuery = `MATCH (f:File)-[:IMPORTS]->(m:Module)
				            WHERE f.repositoryId = $repositoryId
				            RETURN DISTINCT m.id AS id, m.name AS label,
				                   m.path AS path LIMIT $limit`
			}
			res, err = tx.Run(ctx, modQuery, params)
			if err != nil {
				return err
			}
			for res.Next(ctx) {
				rec := res.Record()
				id := strVal(rec, "id")
				if id == "" || seen[id] {
					continue
				}
				if len(proj.Nodes) >= opts.MaxNodes {
					proj.Truncated = true
					break
				}
				seen[id] = true
				proj.Nodes = append(proj.Nodes, ProjectionNode{
					ID: id, Label: strVal(rec, "label"), Type: "module",
					Path: strVal(rec, "path"), Confidence: 1.0,
				})
			}
			if err := res.Err(); err != nil {
				return err
			}
		}

		// --- Edges, restricted to nodes actually present ---
		//
		// CONTAINS, DEFINES and HAS_DOCUMENT carry the structural skeleton:
		// repo→directory→file→symbol. They were once omitted because the
		// renderer nested children inside their parent's box and drawing the
		// arrows too would have doubled every containment relationship. The
		// current renderer has no compound nodes, so leaving them out expressed
		// containment nowhere at all and left most of the graph as unconnected
		// dots — 100% of the nodes in a docs-only repository.
		//
		// MODIFIES, AUTHORED and HAS_COMMIT stay out: their Commit and Author
		// endpoints are not part of this projection, so they would be dropped
		// below regardless.
		edgeFilter := ""
		if opts.RepositoryID != "" {
			edgeFilter = " AND (a.repositoryId = $repositoryId OR b.repositoryId = $repositoryId)"
		}
		// Edges get their own cap: they outnumber nodes, and reusing the node
		// budget silently dropped relationships between nodes that were present.
		params["edgeLimit"] = opts.MaxNodes * 4
		res, err = tx.Run(ctx, `
			MATCH (a)-[rel]->(b)
			WHERE type(rel) IN ['CONTAINS','DEFINES','HAS_DOCUMENT',
			                    'CALLS','IMPLEMENTS','IMPORTS','DOCUMENTS',
			                    'DESCRIBES_PACKAGE','REFERENCES_FILE','DOCUMENTED_BY',
			                    'BELONGS_TO','POSSIBLY_RENAMED_TO']`+edgeFilter+`
			RETURN a.id AS source, b.id AS target, type(rel) AS type,
			       coalesce(rel.confidence, 1.0) AS confidence,
			       coalesce(rel.resolution, '') AS resolution
			LIMIT $edgeLimit`, params)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			src, dst := strVal(rec, "source"), strVal(rec, "target")
			// Dropping edges whose endpoints were capped out keeps the client
			// from having to tolerate dangling references.
			if !seen[src] || !seen[dst] {
				continue
			}
			typ := strVal(rec, "type")
			proj.Edges = append(proj.Edges, ProjectionEdge{
				ID: src + "-" + typ + "->" + dst, Source: src, Target: dst,
				Type: typ, Confidence: fltVal(rec, "confidence"),
				Resolution: strVal(rec, "resolution"),
			})
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("building topology: %w", err)
	}

	if len(proj.Nodes) >= opts.MaxNodes {
		proj.Truncated = true
	}
	return proj, nil
}
