// Package identity assigns and resolves stable entity identities (spec §12).
//
// Stable identity is what makes incremental updates possible at all: without
// it, every reparse would produce fresh nodes and the graph could not track
// renames, history, or user annotations (spec §12.1).
package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"strconv"
	"strings"

	"github.com/john-jpet/petfolio/internal/parser"
)

// hashComponents joins identity components with a separator that cannot appear
// in any of them, then hashes. Hashing rather than concatenating keeps IDs a
// bounded length even for deeply qualified generic signatures, and avoids
// ambiguity between components.
func hashComponents(parts ...string) string {
	sum := sha256.Sum256([]byte(strings.Join(parts, "\x1f")))
	return hex.EncodeToString(sum[:])[:32]
}

// RepositoryID is derived from GitHub's numeric repository ID, which survives
// renames and transfers — owner/name does not (spec §12.2).
func RepositoryID(githubRepositoryID int64) string {
	return "repo:" + strconv.FormatInt(githubRepositoryID, 10)
}

// LogicalFileID identifies a file across renames (spec §12.3).
//
// Seeded from the path a file was *first* seen at, so a later move does not
// change it: the resolver detects the rename and carries this ID forward
// rather than minting a new one.
func LogicalFileID(repositoryID, firstSeenPath, firstSeenCommit string) string {
	return hashComponents(repositoryID, firstSeenPath, firstSeenCommit)
}

// FileID composes the full file identity (spec §12.3).
func FileID(repositoryID, logicalFileID string) string {
	return "file:" + repositoryID + ":" + logicalFileID
}

// DirectoryID identifies a directory. Directories are pure structure with no
// content of their own, so path is sufficient and stable.
func DirectoryID(repositoryID, dirPath string) string {
	return "dir:" + repositoryID + ":" + hashComponents(dirPath)
}

// PackageID identifies a package or module within a repository.
func PackageID(repositoryID, packagePath string) string {
	return "pkg:" + repositoryID + ":" + hashComponents(packagePath)
}

// SymbolIDInput carries the components of symbol identity (spec §12.4).
type SymbolIDInput struct {
	RepositoryID string
	Language     parser.Language
	Kind         parser.SymbolKind
	// QualifiedName includes the namespace and any owning type.
	QualifiedName string
	// Signature must be the normalized form, so parameter renames and
	// reformatting do not change identity.
	Signature string
	Namespace string
	// FileID is the owning file. Spec §12.4 lists it as an identity component,
	// but §12.6 requires identity to survive a move between files. Both hold
	// because this only produces a *candidate*: when the resolver matches an
	// existing symbol on a lower rung, it keeps that symbol's original ID
	// instead of this candidate.
	FileID string
}

// SymbolID computes the candidate identity for a symbol.
func SymbolID(in SymbolIDInput) string {
	return "sym:" + in.RepositoryID + ":" + hashComponents(
		string(in.Language),
		string(in.Kind),
		in.QualifiedName,
		in.Signature,
		in.Namespace,
		in.FileID,
	)
}

// SymbolIDFor is the common path: build a candidate ID from parser output.
func SymbolIDFor(repositoryID, fileID string, s parser.Symbol) string {
	return SymbolID(SymbolIDInput{
		RepositoryID:  repositoryID,
		Language:      s.Language,
		Kind:          s.Kind,
		QualifiedName: s.QualifiedName,
		Signature:     s.Signature,
		Namespace:     s.Namespace,
		FileID:        fileID,
	})
}

// CommitID identifies a commit. The SHA is already globally unique; the
// repository prefix keeps commits from distinct repositories separate in views
// that span repositories.
func CommitID(repositoryID, sha string) string {
	return "commit:" + repositoryID + ":" + sha
}

// DocumentID identifies a documentation file (spec §15.1).
func DocumentID(repositoryID, fileID string) string {
	return "doc:" + repositoryID + ":" + fileID
}

// SectionID identifies a section within a document by its heading path, so a
// section keeps identity when surrounding prose changes.
func SectionID(documentID, headingPath string) string {
	return "docsec:" + documentID + ":" + hashComponents(headingPath)
}

// ChunkID identifies a chunk within a section. Ordinal is included because a
// section can hold several chunks with identical headings.
func ChunkID(sectionID string, ordinal int, contentHash string) string {
	return "docchunk:" + sectionID + ":" + hashComponents(strconv.Itoa(ordinal), contentHash)
}

// ConceptID identifies a concept. Concepts are deliberately global rather than
// repository-scoped: cross-repository concept sharing is the point of the
// portfolio graph (spec §18.4).
func ConceptID(name string) string {
	return "concept:" + hashComponents(NormalizeConceptName(name))
}

// NormalizeConceptName canonicalizes a concept label so "Write-Ahead Logging",
// "write ahead logging" and "WAL " resolve to one node.
func NormalizeConceptName(name string) string {
	lower := strings.ToLower(strings.TrimSpace(name))
	replacer := strings.NewReplacer("-", " ", "_", " ", "/", " ")
	lower = replacer.Replace(lower)
	return strings.Join(strings.Fields(lower), " ")
}

// TechnologyID identifies a technology, also global for cross-repo sharing.
func TechnologyID(name string) string {
	return "tech:" + hashComponents(NormalizeConceptName(name))
}

// EvidenceID identifies an evidence node (spec §14.4).
//
// Derived from the exact source span it points at, so re-deriving the same
// evidence is idempotent while a shifted line range produces a distinct node
// that can be revalidated (spec §14.5).
func EvidenceID(repositoryID, fileID string, startLine, endLine int, excerptHash, extractor string) string {
	return "evidence:" + repositoryID + ":" + hashComponents(
		fileID,
		strconv.Itoa(startLine),
		strconv.Itoa(endLine),
		excerptHash,
		extractor,
	)
}

// ProjectID identifies a project (spec §13.3).
func ProjectID(slug string) string {
	return "project:" + hashComponents(NormalizeConceptName(slug))
}
