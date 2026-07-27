package store

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/neo4j/neo4j-go-driver/v5/neo4j"
)

// GraphSchemaVersion is stamped onto repositories at index time. Bumping it
// incompatibly is a full-rebuild trigger (spec §9.8).
const GraphSchemaVersion = "1.0.0"

// graphSchemaStatements are the constraints and indexes from spec §27.
//
// On the :Symbol label — the spec is internally inconsistent here. §13.6 lists
// Function/Method/Class/Struct/Interface as distinct node labels, while §27
// declares a uniqueness constraint on (n:Symbol) and §11.5 writes relationships
// as `File DEFINES Symbol`. We satisfy both with Neo4j multi-labels: every
// symbol node carries :Symbol plus its specific label (e.g. :Symbol:Function)
// and a `kind` property. Traversals can match the general case via :Symbol and
// the specific case via :Function, and the §27 constraint still applies.
//
// Every statement is IF NOT EXISTS, so bootstrap is safe to re-run on start.
var graphSchemaStatements = []struct {
	name   string
	cypher string
}{
	// --- Uniqueness constraints on stable IDs (spec §12, §27) ---
	{"repository_id_unique", `CREATE CONSTRAINT repository_id_unique IF NOT EXISTS
		FOR (n:Repository) REQUIRE n.id IS UNIQUE`},
	{"project_id_unique", `CREATE CONSTRAINT project_id_unique IF NOT EXISTS
		FOR (n:Project) REQUIRE n.id IS UNIQUE`},
	{"directory_id_unique", `CREATE CONSTRAINT directory_id_unique IF NOT EXISTS
		FOR (n:Directory) REQUIRE n.id IS UNIQUE`},
	{"file_id_unique", `CREATE CONSTRAINT file_id_unique IF NOT EXISTS
		FOR (n:File) REQUIRE n.id IS UNIQUE`},
	{"package_id_unique", `CREATE CONSTRAINT package_id_unique IF NOT EXISTS
		FOR (n:Package) REQUIRE n.id IS UNIQUE`},
	{"symbol_id_unique", `CREATE CONSTRAINT symbol_id_unique IF NOT EXISTS
		FOR (n:Symbol) REQUIRE n.id IS UNIQUE`},
	{"concept_id_unique", `CREATE CONSTRAINT concept_id_unique IF NOT EXISTS
		FOR (n:Concept) REQUIRE n.id IS UNIQUE`},
	{"technology_id_unique", `CREATE CONSTRAINT technology_id_unique IF NOT EXISTS
		FOR (n:Technology) REQUIRE n.id IS UNIQUE`},
	{"commit_id_unique", `CREATE CONSTRAINT commit_id_unique IF NOT EXISTS
		FOR (n:Commit) REQUIRE n.id IS UNIQUE`},
	{"document_id_unique", `CREATE CONSTRAINT document_id_unique IF NOT EXISTS
		FOR (n:Document) REQUIRE n.id IS UNIQUE`},
	{"doc_chunk_id_unique", `CREATE CONSTRAINT doc_chunk_id_unique IF NOT EXISTS
		FOR (n:DocumentationChunk) REQUIRE n.id IS UNIQUE`},
	// Evidence backs every inferred claim (spec §14.4) and is cited by the LLM
	// answer contract (§21.3), so its identity must be unique too.
	{"evidence_id_unique", `CREATE CONSTRAINT evidence_id_unique IF NOT EXISTS
		FOR (n:Evidence) REQUIRE n.id IS UNIQUE`},

	// --- Lookup indexes (spec §27) ---
	{"file_path_index", `CREATE INDEX file_path_index IF NOT EXISTS
		FOR (n:File) ON (n.repositoryId, n.path)`},
	{"symbol_qualified_name_index", `CREATE INDEX symbol_qualified_name_index IF NOT EXISTS
		FOR (n:Symbol) ON (n.repositoryId, n.qualifiedName)`},
	// Retrieval resolves questions to entities partly by name (spec §20.3).
	{"symbol_name_index", `CREATE INDEX symbol_name_index IF NOT EXISTS
		FOR (n:Symbol) ON (n.repositoryId, n.name)`},
	{"directory_path_index", `CREATE INDEX directory_path_index IF NOT EXISTS
		FOR (n:Directory) ON (n.repositoryId, n.path)`},
	// Stale-evidence sweeps filter on status (spec §14.5).
	{"evidence_status_index", `CREATE INDEX evidence_status_index IF NOT EXISTS
		FOR (n:Evidence) ON (n.status)`},

	// --- Full-text entity search (spec §27, §20.3) ---
	// Neo4j 5 syntax; the (n:A|B|C) form does not parse on 4.x.
	{"entity_search", `CREATE FULLTEXT INDEX entity_search IF NOT EXISTS
		FOR (n:Project|Repository|File|Symbol|Concept|Technology|Decision)
		ON EACH [n.name, n.qualifiedName, n.description]`},
	// Documentation is retrieved by prose, not by identifier, so it gets its
	// own analyzer target rather than being folded into entity_search.
	{"documentation_search", `CREATE FULLTEXT INDEX documentation_search IF NOT EXISTS
		FOR (n:Document|DocumentSection|DocumentationChunk)
		ON EACH [n.title, n.headingPath, n.text]`},
}

// EnsureGraphSchema applies all constraints and indexes idempotently, then
// waits for them to come online so the first ingest cannot race a half-built
// index. Safe to call on every start.
func (n *Neo4j) EnsureGraphSchema(ctx context.Context) error {
	session := n.Session(ctx)
	defer func() { _ = session.Close(ctx) }()

	for _, stmt := range graphSchemaStatements {
		// Schema commands cannot run inside an explicit transaction function.
		if _, err := session.Run(ctx, stmt.cypher, nil); err != nil {
			return fmt.Errorf("applying graph schema %q: %w", stmt.name, err)
		}
	}

	if _, err := session.Run(ctx, "CALL db.awaitIndexes(300)", nil); err != nil {
		return fmt.Errorf("waiting for indexes to come online: %w", err)
	}

	slog.Info("graph schema ensured",
		"statements", len(graphSchemaStatements),
		"schema_version", GraphSchemaVersion)
	return nil
}

// GraphCounts returns node and relationship totals, for the readiness and
// observability surfaces (spec §30.2 "node count by type").
func (n *Neo4j) GraphCounts(ctx context.Context) (nodes, rels int64, err error) {
	session := n.Session(ctx)
	defer func() { _ = session.Close(ctx) }()

	res, err := session.Run(ctx, `
		MATCH (n) WITH count(n) AS nodes
		CALL () { MATCH ()-[r]->() RETURN count(r) AS rels }
		RETURN nodes, rels`, nil)
	if err != nil {
		return 0, 0, fmt.Errorf("counting graph: %w", err)
	}
	rec, err := res.Single(ctx)
	if err != nil {
		return 0, 0, fmt.Errorf("reading graph counts: %w", err)
	}
	nodes, _, err = neo4j.GetRecordValue[int64](rec, "nodes")
	if err != nil {
		return 0, 0, fmt.Errorf("reading node count: %w", err)
	}
	rels, _, err = neo4j.GetRecordValue[int64](rec, "rels")
	if err != nil {
		return 0, 0, fmt.Errorf("reading relationship count: %w", err)
	}
	return nodes, rels, nil
}
