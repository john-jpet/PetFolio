// Package graph applies mutations to the Neo4j knowledge graph.
//
// Two invariants govern everything here:
//
//   - Every mutation is idempotent. Nodes are MERGEd on stable IDs so a retried
//     job converges rather than duplicating (spec §9.6). This is what makes a
//     failed sync safe to re-run.
//   - Every node and relationship carries provenance. An entity that cannot be
//     traced back to a repository, file, commit and line range cannot support a
//     citation, and unciteable evidence is what §36.4 exists to prevent.
package graph

import (
	"github.com/john-jpet/petfolio/internal/parser"
)

// Extractor names the component that produced an entity (spec §14.2).
const (
	ExtractorParser   = "tree-sitter-parser"
	ExtractorGit      = "git-metadata"
	ExtractorMarkdown = "markdown-parser"
)

// Status distinguishes the current graph from retained history (spec §14.2).
const (
	StatusCurrent    = "current"
	StatusHistorical = "historical"
)

// Provenance is the trace attached to every extracted entity (spec §14.2, §14.3).
type Provenance struct {
	RepositoryID     string  `json:"repositoryId"`
	FileID           string  `json:"fileId"`
	Path             string  `json:"path"`
	Commit           string  `json:"sourceCommit"`
	StartLine        int     `json:"startLine"`
	EndLine          int     `json:"endLine"`
	StartByte        int     `json:"startByte"`
	EndByte          int     `json:"endByte"`
	Extractor        string  `json:"extractor"`
	ExtractorVersion string  `json:"extractorVersion"`
	ParserVersion    string  `json:"parserVersion"`
	Confidence       float64 `json:"confidence"`
	Status           string  `json:"status"`
}

// RepositoryNode is the root of a repository's subgraph.
type RepositoryNode struct {
	ID            string
	GitHubID      int64
	Owner         string
	Name          string
	FullName      string
	Visibility    string
	DefaultBranch string
	IndexedBranch string
	IndexedCommit string
	Description   string
}

// SymbolNode is one symbol to upsert.
type SymbolNode struct {
	ID             string
	Kind           parser.SymbolKind
	Name           string
	QualifiedName  string
	Signature      string
	Visibility     string
	Namespace      string
	Language       parser.Language
	Documentation  string
	ContentHash    string
	StructuralHash string
	ParentSymbol   string
	Provenance     Provenance

	// PossiblyRenamedFrom holds prior symbol IDs when the resolver could not
	// disambiguate a rename. Recorded as explicit edges rather than merged
	// (spec §12.6).
	PossiblyRenamedFrom []string
}

// FileNode is one file to upsert, with everything it declares.
type FileNode struct {
	ID          string
	LogicalID   string
	Path        string
	Language    parser.Language
	Package     string
	ContentHash string
	SizeBytes   int64
	Provenance  Provenance

	Symbols []SymbolNode
	Imports []parser.Import
}

// CallEdge is a resolved call relationship between two symbols.
type CallEdge struct {
	FromSymbolID string
	ToSymbolID   string
	// ToName is retained for unresolved edges, where no target node exists.
	ToName           string
	Resolution       parser.Resolution
	Confidence       float64
	ResolutionMethod string
	Provenance       Provenance
}

// ImplementsEdge records a type satisfying an interface (spec §11.5).
type ImplementsEdge struct {
	SymbolID    string
	InterfaceID string
	Confidence  float64
	Method      string
	Provenance  Provenance
}

// CommitNode is a commit in the engineering-history layer (spec §17.1).
type CommitNode struct {
	ID           string
	SHA          string
	RepositoryID string
	Message      string
	AuthorName   string
	AuthorEmail  string
	AuthoredAt   string
	CommittedAt  string
	ParentSHAs   []string
}

// symbolLabel maps a symbol kind to its specific Neo4j label.
//
// Every symbol node also carries :Symbol. See internal/store/graphschema.go for
// why both labels exist.
func symbolLabel(kind parser.SymbolKind) string {
	switch kind {
	case parser.KindFunction:
		return "Function"
	case parser.KindMethod:
		return "Method"
	case parser.KindStruct:
		return "Struct"
	case parser.KindInterface:
		return "Interface"
	case parser.KindClass:
		return "Class"
	case parser.KindEnum:
		return "Enum"
	case parser.KindTypeAlias:
		return "TypeAlias"
	case parser.KindConstant:
		return "Constant"
	case parser.KindVariable:
		return "Variable"
	case parser.KindField:
		return "Field"
	default:
		return "Symbol"
	}
}

// provenanceMap flattens provenance for use as Cypher parameters.
func provenanceMap(p Provenance) map[string]any {
	return map[string]any{
		"repositoryId":     p.RepositoryID,
		"fileId":           p.FileID,
		"path":             p.Path,
		"sourceCommit":     p.Commit,
		"startLine":        p.StartLine,
		"endLine":          p.EndLine,
		"startByte":        p.StartByte,
		"endByte":          p.EndByte,
		"extractor":        p.Extractor,
		"extractorVersion": p.ExtractorVersion,
		"parserVersion":    p.ParserVersion,
		"confidence":       p.Confidence,
		"status":           p.Status,
	}
}
