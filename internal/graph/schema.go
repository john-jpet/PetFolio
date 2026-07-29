package graph

import (
	"context"
	"fmt"
	"sort"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// TypeCount describes one node label or relationship type.
type TypeCount struct {
	Name  string `json:"name"`
	Count int64  `json:"count"`
	// Layer groups the type by the graph layer it belongs to (spec §13.1).
	Layer string `json:"layer"`
	// Description explains what the type represents.
	Description string `json:"description"`
	// Primary marks the label that uniquely identifies a node. Symbol nodes
	// carry two labels, so summing every label count would double-count them.
	Primary bool `json:"primary"`
	// Shared marks a type that is not owned by any one repository — an imported
	// module and a commit author are referenced, not contained. Under a
	// repository scope these are reached by traversal rather than by
	// repositoryId, and counted for every repository that reaches them.
	Shared bool `json:"shared,omitempty"`
}

// SchemaSummary is the dashboard payload.
type SchemaSummary struct {
	Scope string `json:"scope"`
	// DistinctNodes is the true node count. LabelAssignments exceeds it because
	// symbols carry both :Symbol and a specific label — surfacing both prevents
	// the dashboard from appearing to double-count.
	DistinctNodes    int64       `json:"distinct_nodes"`
	LabelAssignments int64       `json:"label_assignments"`
	TotalEdges       int64       `json:"total_edges"`
	NodeTypes        []TypeCount `json:"node_types"`
	EdgeTypes        []TypeCount `json:"edge_types"`
}

// nodeTypeInfo documents each label. Kept beside the query so the dashboard
// explains the model rather than listing bare names.
var nodeTypeInfo = map[string]struct {
	layer, desc string
	primary     bool
}{
	"Repository":         {"Repository", "A registered GitHub repository, keyed on its numeric GitHub ID", true},
	"Directory":          {"Repository", "A directory; nests recursively via CONTAINS", true},
	"File":               {"Repository", "A source or documentation file at the indexed commit", true},
	"Package":            {"Repository", "A package or module grouping files", true},
	"Module":             {"Repository", "An import target, frequently external (fmt, react, os)", true},
	"Symbol":             {"Symbol", "Every declaration carries this label plus a specific one", false},
	"Function":           {"Symbol", "A standalone function", true},
	"Method":             {"Symbol", "A function bound to a type or class", true},
	"Struct":             {"Symbol", "A Go struct", true},
	"Class":              {"Symbol", "A TypeScript or Python class", true},
	"Interface":          {"Symbol", "An interface or protocol", true},
	"Enum":               {"Symbol", "An enumeration", true},
	"TypeAlias":          {"Symbol", "A named type alias", true},
	"Constant":           {"Symbol", "A declared constant", true},
	"Variable":           {"Symbol", "A package or module level variable", true},
	"Field":              {"Symbol", "A struct or class field", true},
	"Document":           {"Semantic Evidence", "A parsed Markdown document", true},
	"DocumentSection":    {"Semantic Evidence", "A heading-delimited region of a document", true},
	"DocumentationChunk": {"Semantic Evidence", "An embeddable unit of prose, the citation target for docs", true},
	"Evidence":           {"Semantic Evidence", "Source-backed support for an inferred claim (not yet populated)", true},
	"Concept":            {"Semantic Evidence", "An engineering concept shared across repositories (not yet populated)", true},
	"Decision":           {"Semantic Evidence", "A recorded design decision (not yet populated)", true},
	"Commit":             {"Engineering History", "A git commit", true},
	"Author":             {"Engineering History", "A commit author, keyed on email", true},
	"Project":            {"Portfolio", "A product or effort spanning repositories (not yet populated)", true},
	"Technology":         {"Portfolio", "A technology or framework (not yet populated)", true},
}

var edgeTypeInfo = map[string]struct{ layer, desc string }{
	"CONTAINS":            {"Structure", "Repo→Directory, Directory→File, Type→Method, Document→Section→Chunk"},
	"DEFINES":             {"Structure", "File → the symbols it declares"},
	"BELONGS_TO":          {"Structure", "File → its package"},
	"IMPORTS":             {"Structure", "File → an imported module"},
	"CALLS":               {"Symbol", "Symbol → Symbol, carrying confidence and resolution class"},
	"IMPLEMENTS":          {"Symbol", "Type → Interface, inferred from method-set containment"},
	"POSSIBLY_RENAMED_TO": {"Symbol", "Recorded when a rename was too ambiguous to merge"},
	"HAS_DOCUMENT":        {"Documentation", "File → its parsed document"},
	"DOCUMENTS":           {"Documentation", "Documentation chunk → the symbol it describes"},
	"DOCUMENTED_BY":       {"Documentation", "Symbol → the chunk describing it (reverse of DOCUMENTS)"},
	"DESCRIBES_PACKAGE":   {"Documentation", "Documentation chunk → a package it describes"},
	"HAS_COMMIT":          {"History", "Repository → commit"},
	"MODIFIES":            {"History", "Commit → the files it changed"},
	"AUTHORED":            {"History", "Author → commit"},
	"REFERENCES_FILE":     {"Documentation", "Documentation chunk → a file it mentions"},
}

// SchemaSummary counts node labels and relationship types.
//
// When repositoryID is empty the whole graph is summarized; otherwise counts
// are scoped to one repository.
func (r *Reader) SchemaSummary(ctx context.Context, repositoryID string) (*SchemaSummary, error) {
	scope := "all repositories"
	if repositoryID != "" {
		scope = repositoryID
	}
	out := &SchemaSummary{Scope: scope, NodeTypes: []TypeCount{}, EdgeTypes: []TypeCount{}}

	// Scoping predicate. Repository nodes carry no repositoryId of their own,
	// so they are matched by id instead.
	//
	// Two forms are needed: one that opens its own WHERE, and one that appends
	// to a query that already has one. The predicate is parenthesised because it
	// is a disjunction — without the parentheses the OR would swallow whatever
	// condition it is ANDed onto.
	scopeWhere, scopeAnd := "", ""
	params := map[string]any{}
	if repositoryID != "" {
		pred := "(n.repositoryId = $repositoryId OR n.id = $repositoryId)"
		scopeWhere = " WHERE " + pred
		scopeAnd = " AND " + pred
		params["repositoryId"] = repositoryID
	}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		// Label counts. db.labels() reports every declared label including
		// unused ones, which is desirable here — an empty layer should still
		// appear so the model is visible.
		res, err := tx.Run(ctx, `
			CALL db.labels() YIELD label
			CALL (label) {
				MATCH (n) WHERE label IN labels(n)`+scopeAnd+`
				RETURN count(n) AS c
			}
			RETURN label, c`, params)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			name := strVal(rec, "label")
			info := nodeTypeInfo[name]
			layer, desc, primary := info.layer, info.desc, info.primary
			if layer == "" {
				layer, desc, primary = "Other", "", true
			}
			count := intVal(rec, "c")
			out.NodeTypes = append(out.NodeTypes, TypeCount{
				Name: name, Count: count, Layer: layer,
				Description: desc, Primary: primary,
			})
			out.LabelAssignments += count
		}
		if err := res.Err(); err != nil {
			return err
		}

		if repositoryID != "" {
			// Modules and authors are reached, not owned: they deliberately carry
			// no repositoryId, so the scoped label count above reports zero of
			// them even when the repository imports dozens. Traversal is the only
			// honest way to attribute them, and they stay flagged Shared so the
			// dashboard does not imply this repository owns them.
			res, err = tx.Run(ctx, `
				MATCH (:File {repositoryId: $repositoryId})-[:IMPORTS]->(m:Module)
				RETURN 'Module' AS label, count(DISTINCT m) AS c
				UNION
				MATCH (a:Author)-[:AUTHORED]->(:Commit {repositoryId: $repositoryId})
				RETURN 'Author' AS label, count(DISTINCT a) AS c`, params)
			if err != nil {
				return err
			}
			reached := map[string]int64{}
			for res.Next(ctx) {
				rec := res.Record()
				reached[strVal(rec, "label")] = intVal(rec, "c")
			}
			if err := res.Err(); err != nil {
				return err
			}
			for i := range out.NodeTypes {
				if n, ok := reached[out.NodeTypes[i].Name]; ok && n > 0 {
					// Replace the zero from the label query, and do not fold these
					// into LabelAssignments: they are not this repository's nodes.
					out.NodeTypes[i].Count = n
					out.NodeTypes[i].Shared = true
				}
			}
		}

		// True node count, independent of how many labels each node carries.
		res, err = tx.Run(ctx, `MATCH (n)`+scopeWhere+` RETURN count(n) AS c`, params)
		if err != nil {
			return err
		}
		if rec, err := res.Single(ctx); err == nil {
			out.DistinctNodes = intVal(rec, "c")
		}

		edgeClause := ""
		if repositoryID != "" {
			// An edge belongs to the scope when either endpoint does.
			edgeClause = ` WHERE a.repositoryId = $repositoryId OR b.repositoryId = $repositoryId
			               OR a.id = $repositoryId OR b.id = $repositoryId`
		}
		res, err = tx.Run(ctx, `
			MATCH (a)-[rel]->(b)`+edgeClause+`
			RETURN type(rel) AS t, count(rel) AS c`, params)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			name := strVal(rec, "t")
			info := edgeTypeInfo[name]
			layer, desc := info.layer, info.desc
			if layer == "" {
				layer = "Other"
			}
			count := intVal(rec, "c")
			out.EdgeTypes = append(out.EdgeTypes, TypeCount{
				Name: name, Count: count, Layer: layer, Description: desc, Primary: true,
			})
			out.TotalEdges += count
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("summarizing graph schema: %w", err)
	}

	// Populated types first, then alphabetical — so a glance shows what exists
	// without hiding the declared-but-empty layers.
	byCountThenName := func(s []TypeCount) {
		sort.Slice(s, func(i, j int) bool {
			if (s[i].Count > 0) != (s[j].Count > 0) {
				return s[i].Count > 0
			}
			if s[i].Count != s[j].Count {
				return s[i].Count > s[j].Count
			}
			return s[i].Name < s[j].Name
		})
	}
	byCountThenName(out.NodeTypes)
	byCountThenName(out.EdgeTypes)

	return out, nil
}

// RepositorySummary is one row of the multi-repository overview.
type RepositorySummary struct {
	// GraphID identifies the subgraph. RepositoryID is the registry UUID, which
	// the graph does not know and the API fills in — everywhere else in this API
	// `repository_id` means the registry UUID, so it has to mean that here too.
	GraphID      string           `json:"graph_id"`
	RepositoryID string           `json:"repository_id"`
	Name         string           `json:"name"`
	Files        int64            `json:"files"`
	Symbols      int64            `json:"symbols"`
	Calls        int64            `json:"calls"`
	Languages    map[string]int64 `json:"languages"`
}

// RepositorySummaries reports per-repository totals for the dashboard.
func (r *Reader) RepositorySummaries(ctx context.Context) ([]RepositorySummary, error) {
	var out []RepositorySummary
	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		res, err := tx.Run(ctx, `
			MATCH (repo:Repository)
			OPTIONAL MATCH (f:File {repositoryId: repo.id})
			WHERE coalesce(f.deleted, false) = false
			WITH repo, collect(DISTINCT f) AS files
			OPTIONAL MATCH (s:Symbol {repositoryId: repo.id}) WHERE coalesce(s.active, true)
			WITH repo, files, collect(DISTINCT s) AS syms
			OPTIONAL MATCH (:Symbol {repositoryId: repo.id})-[c:CALLS]->()
			RETURN repo.id AS id, repo.qualifiedName AS name,
			       size(files) AS files, size(syms) AS symbols, count(c) AS calls,
			       [f IN files | f.language] AS langs
			ORDER BY symbols DESC`, nil)
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			rs := RepositorySummary{
				GraphID:   strVal(rec, "id"),
				Name:      strVal(rec, "name"),
				Files:     intVal(rec, "files"),
				Symbols:   intVal(rec, "symbols"),
				Calls:     intVal(rec, "calls"),
				Languages: map[string]int64{},
			}
			if v, ok := rec.Get("langs"); ok && v != nil {
				if list, ok := v.([]any); ok {
					for _, item := range list {
						if lang, ok := item.(string); ok && lang != "" {
							rs.Languages[lang]++
						}
					}
				}
			}
			out = append(out, rs)
		}
		return res.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("summarizing repositories: %w", err)
	}
	return out, nil
}
