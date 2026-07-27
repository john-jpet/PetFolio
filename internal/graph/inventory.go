package graph

import (
	"context"
	"fmt"
	"sort"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// TypeCount is one entity or relationship type and how many of it are in scope.
type TypeCount struct {
	Type  string `json:"type"`
	Count int64  `json:"count"`
	// Shared marks a type whose nodes are not owned by any one repository —
	// modules and authors are reached through this repository but counted
	// against every repository that reaches them.
	Shared bool `json:"shared,omitempty"`
}

// GraphInventory is the full census of a scope: every node type and every
// relationship type present, with counts.
//
// Distinct from RepositoryStats, which answers "did the index land" with a
// fixed set of numbers. This answers "what is actually in the graph", so it
// enumerates whatever types exist rather than a hardcoded list — a node type
// added by a future extractor shows up here without a code change.
type GraphInventory struct {
	// Scope names the repository these counts cover. The graph will hold more
	// than one repository eventually; every number here is scoped to this one.
	Scope         string      `json:"scope"`
	ScopeID       string      `json:"scope_id"`
	NodeTypes     []TypeCount `json:"node_types"`
	EdgeTypes     []TypeCount `json:"edge_types"`
	TotalNodes    int64       `json:"total_nodes"`
	TotalEdges    int64       `json:"total_edges"`
	IndexedCommit string      `json:"indexed_commit,omitempty"`
}

// GraphInventory counts every node and relationship type within one
// repository's scope.
//
// Scope is "carries this repository's ID", plus the repository node itself.
// Two node types cannot be scoped that way: Module and Author are deliberately
// shared between repositories (an imported module and a commit author are not
// owned by whoever references them), so they are counted by traversal from
// this repository's files and commits and flagged as shared.
func (r *Reader) GraphInventory(ctx context.Context, repositoryID string) (*GraphInventory, error) {
	inv := &GraphInventory{
		ScopeID:   repositoryID,
		NodeTypes: []TypeCount{},
		EdgeTypes: []TypeCount{},
	}

	err := r.read(ctx, func(tx neo4j.ManagedTransaction) error {
		// Node types. Symbols are reported by kind rather than by label, so the
		// dashboard's taxonomy matches the one the graph view draws.
		res, err := tx.Run(ctx, `
			MATCH (n)
			WHERE n.repositoryId = $repositoryId OR n.id = $repositoryId
			WITH coalesce(n.kind, head(labels(n))) AS type, n
			WHERE coalesce(n.deleted, false) = false AND coalesce(n.active, true)
			RETURN type, count(*) AS c
			ORDER BY c DESC, type`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for res.Next(ctx) {
			rec := res.Record()
			inv.NodeTypes = append(inv.NodeTypes, TypeCount{
				Type: strVal(rec, "type"), Count: intVal(rec, "c"),
			})
		}
		if err := res.Err(); err != nil {
			return err
		}

		// Modules and authors, reached rather than owned.
		shared, err := tx.Run(ctx, `
			MATCH (:File {repositoryId: $repositoryId})-[:IMPORTS]->(m:Module)
			RETURN 'Module' AS type, count(DISTINCT m) AS c
			UNION
			MATCH (a:Author)-[:AUTHORED]->(:Commit {repositoryId: $repositoryId})
			RETURN 'Author' AS type, count(DISTINCT a) AS c`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for shared.Next(ctx) {
			rec := shared.Record()
			if n := intVal(rec, "c"); n > 0 {
				inv.NodeTypes = append(inv.NodeTypes, TypeCount{
					Type: strVal(rec, "type"), Count: n, Shared: true,
				})
			}
		}
		if err := shared.Err(); err != nil {
			return err
		}

		// Relationship types. An edge is in scope when either end is, which is
		// what pulls in the edges reaching shared nodes (IMPORTS to a Module,
		// AUTHORED from an Author) without double-counting them elsewhere.
		edgeRes, err := tx.Run(ctx, `
			MATCH (a)-[rel]->(b)
			WHERE a.repositoryId = $repositoryId OR b.repositoryId = $repositoryId
			   OR a.id = $repositoryId OR b.id = $repositoryId
			RETURN type(rel) AS type, count(*) AS c
			ORDER BY c DESC, type`,
			map[string]any{"repositoryId": repositoryID})
		if err != nil {
			return err
		}
		for edgeRes.Next(ctx) {
			rec := edgeRes.Record()
			inv.EdgeTypes = append(inv.EdgeTypes, TypeCount{
				Type: strVal(rec, "type"), Count: intVal(rec, "c"),
			})
		}
		return edgeRes.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("building graph inventory for %s: %w", repositoryID, err)
	}

	// The shared types are appended after the main query's ordering, so sort
	// the whole list once rather than leaving them stranded at the bottom.
	sort.SliceStable(inv.NodeTypes, func(i, j int) bool {
		if inv.NodeTypes[i].Count != inv.NodeTypes[j].Count {
			return inv.NodeTypes[i].Count > inv.NodeTypes[j].Count
		}
		return inv.NodeTypes[i].Type < inv.NodeTypes[j].Type
	})
	for _, t := range inv.NodeTypes {
		inv.TotalNodes += t.Count
	}
	for _, t := range inv.EdgeTypes {
		inv.TotalEdges += t.Count
	}
	return inv, nil
}
