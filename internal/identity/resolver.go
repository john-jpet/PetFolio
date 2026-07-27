package identity

import (
	"sort"
	"strings"

	"github.com/john-jpet/petfolio/internal/parser"
)

// ExistingSymbol is a symbol already in the graph, as far as the resolver needs
// to know about it.
type ExistingSymbol struct {
	ID             string
	Name           string
	QualifiedName  string
	Signature      string
	Kind           parser.SymbolKind
	Namespace      string
	FileID         string
	ContentHash    string
	StructuralHash string
	Documentation  string
}

// MatchMethod names the rung of the §12.5 ladder that produced a match.
type MatchMethod string

const (
	MatchStableID       MatchMethod = "stable_id"
	MatchQualifiedSig   MatchMethod = "qualified_name_and_signature"
	MatchContainerSig   MatchMethod = "container_and_signature"
	MatchGitRename      MatchMethod = "git_rename_evidence"
	MatchStructuralHash MatchMethod = "ast_structural_hash"
	MatchBodySimilarity MatchMethod = "body_similarity"
	MatchDocSimilarity  MatchMethod = "documentation_similarity"
	MatchNew            MatchMethod = "unmatched_new_entity"
)

// confidenceByMethod scores each rung. Descending confidence mirrors the
// descending certainty of the ladder in spec §12.5.
var confidenceByMethod = map[MatchMethod]float64{
	MatchStableID:       1.00,
	MatchQualifiedSig:   0.98,
	MatchContainerSig:   0.90,
	MatchGitRename:      0.85,
	MatchStructuralHash: 0.80,
	MatchBodySimilarity: 0.70,
	MatchDocSimilarity:  0.60,
	MatchNew:            1.00, // certain that it is new
}

// Match is the resolver's decision for one parsed symbol.
type Match struct {
	Symbol parser.Symbol
	// ID is the identity to use: an existing symbol's ID when matched, or a
	// freshly minted candidate when new.
	ID         string
	Existing   *ExistingSymbol
	Method     MatchMethod
	Confidence float64
	// IsNew reports that no prior symbol corresponds to this one.
	IsNew bool
	// IsRename reports that identity was carried across a changed name or path.
	IsRename bool
	// Ambiguous reports that several prior symbols were plausible. Identity is
	// NOT merged in this case; the caller emits POSSIBLY_RENAMED_TO edges to
	// the candidates instead of silently picking one (spec §12.6).
	Ambiguous bool
	// AmbiguousWith holds the candidate IDs when Ambiguous is set.
	AmbiguousWith []string
}

// Result is the outcome of resolving one file's symbols.
type Result struct {
	Matches []Match
	// Removed are prior symbols with no counterpart in the new parse. They are
	// marked inactive rather than deleted, so history survives (spec §10.5).
	Removed []ExistingSymbol
}

// Options tunes resolution.
type Options struct {
	// MinConfidence is the threshold below which identity is not preserved.
	// Spec §12.6: identity preservation only occurs above a configured
	// threshold; below it, a new entity is created instead of a risky merge.
	MinConfidence float64
	// RenamedFrom maps a new file path to its previous path when git reported a
	// rename, supplying rung 4 of the ladder (spec §12.5, §10.6).
	RenamedFrom string
}

// DefaultOptions are the resolution defaults.
func DefaultOptions() Options {
	return Options{MinConfidence: 0.75}
}

// ResolveSymbols matches freshly parsed symbols against those already in the
// graph for the same file, implementing the descending-confidence ladder of
// spec §12.5.
//
// The guiding rule is from §12.6 and §36.3: prefer creating a new entity over
// making an uncertain merge. A wrong merge silently corrupts history and is
// hard to detect; a spurious new node is visible and cheap to reconcile.
func ResolveSymbols(repositoryID, fileID string, parsed []parser.Symbol, existing []ExistingSymbol, opts Options) Result {
	if opts.MinConfidence == 0 {
		opts.MinConfidence = DefaultOptions().MinConfidence
	}

	// Index prior symbols for each rung's lookup.
	byID := make(map[string]*ExistingSymbol, len(existing))
	byQualifiedSig := make(map[string][]*ExistingSymbol, len(existing))
	byContainerSig := make(map[string][]*ExistingSymbol, len(existing))
	byStructural := make(map[string][]*ExistingSymbol, len(existing))

	for i := range existing {
		e := &existing[i]
		byID[e.ID] = e
		byQualifiedSig[e.QualifiedName+"\x1f"+e.Signature] = append(byQualifiedSig[e.QualifiedName+"\x1f"+e.Signature], e)
		container := containerOf(e.QualifiedName)
		byContainerSig[container+"\x1f"+e.Signature+"\x1f"+string(e.Kind)] = append(
			byContainerSig[container+"\x1f"+e.Signature+"\x1f"+string(e.Kind)], e)
		if e.StructuralHash != "" {
			byStructural[e.StructuralHash] = append(byStructural[e.StructuralHash], e)
		}
	}

	claimed := make(map[string]bool, len(existing))
	result := Result{Matches: make([]Match, 0, len(parsed))}

	for _, s := range parsed {
		candidateID := SymbolIDFor(repositoryID, fileID, s)
		m := resolveOne(s, candidateID, opts, byID, byQualifiedSig, byContainerSig, byStructural, claimed)
		if m.Existing != nil {
			claimed[m.Existing.ID] = true
		}
		result.Matches = append(result.Matches, m)
	}

	for i := range existing {
		if !claimed[existing[i].ID] {
			result.Removed = append(result.Removed, existing[i])
		}
	}
	return result
}

func resolveOne(
	s parser.Symbol,
	candidateID string,
	opts Options,
	byID map[string]*ExistingSymbol,
	byQualifiedSig, byContainerSig, byStructural map[string][]*ExistingSymbol,
	claimed map[string]bool,
) Match {
	newMatch := func(method MatchMethod, e *ExistingSymbol, isRename bool) Match {
		conf := confidenceByMethod[method]
		// Below threshold, treat as new rather than merging on weak evidence.
		if conf < opts.MinConfidence {
			return Match{
				Symbol: s, ID: candidateID, Method: MatchNew,
				Confidence: confidenceByMethod[MatchNew], IsNew: true,
			}
		}
		return Match{
			Symbol: s, ID: e.ID, Existing: e, Method: method,
			Confidence: conf, IsRename: isRename,
		}
	}

	// Rung 1: exact stable ID. Nothing changed that identity depends on.
	if e, ok := byID[candidateID]; ok && !claimed[e.ID] {
		return newMatch(MatchStableID, e, false)
	}

	// Rung 2: exact qualified name and signature. Body-only edits land here
	// when the owning file's identity shifted.
	if cands := unclaimed(byQualifiedSig[s.QualifiedName+"\x1f"+s.Signature], claimed); len(cands) == 1 {
		return newMatch(MatchQualifiedSig, cands[0], false)
	} else if len(cands) > 1 {
		return ambiguous(s, candidateID, cands)
	}

	// Rung 3: same container and signature, different name. A method renamed
	// in place on the same type.
	key := containerOf(s.QualifiedName) + "\x1f" + s.Signature + "\x1f" + string(s.Kind)
	if cands := unclaimed(byContainerSig[key], claimed); len(cands) == 1 {
		return newMatch(MatchContainerSig, cands[0], cands[0].QualifiedName != s.QualifiedName)
	} else if len(cands) > 1 {
		return ambiguous(s, candidateID, cands)
	}

	// Rung 4 (git rename evidence) is applied by the caller, which knows the
	// file-level rename: it passes the prior file's symbols as `existing`, so a
	// moved-but-unchanged symbol already matched at rung 2 above.

	// Rung 5: AST structural hash. Catches a pure rename where name and
	// qualified name both changed but the shape did not.
	if s.StructuralHash != "" {
		if cands := unclaimed(byStructural[s.StructuralHash], claimed); len(cands) == 1 {
			return newMatch(MatchStructuralHash, cands[0], true)
		} else if len(cands) > 1 {
			// Several identically-shaped symbols — common for trivial getters.
			// Structure alone cannot disambiguate, so do not guess.
			return ambiguous(s, candidateID, cands)
		}
	}

	// Rungs 6 and 7: body and documentation similarity, used only when a single
	// prior symbol is a strong outlier.
	if e, method, ok := bestSimilarity(s, byStructural, byQualifiedSig, claimed); ok {
		return newMatch(method, e, true)
	}

	// Rung 8: genuinely new.
	return Match{
		Symbol: s, ID: candidateID, Method: MatchNew,
		Confidence: confidenceByMethod[MatchNew], IsNew: true,
	}
}

// bestSimilarity implements the weakest rungs of the ladder. It only returns a
// match when exactly one prior symbol clears the bar by a clear margin, since
// similarity is the easiest signal to fool.
func bestSimilarity(
	s parser.Symbol,
	byStructural, byQualifiedSig map[string][]*ExistingSymbol,
	claimed map[string]bool,
) (*ExistingSymbol, MatchMethod, bool) {
	// Gather the unclaimed candidate pool once.
	pool := map[string]*ExistingSymbol{}
	for _, group := range byQualifiedSig {
		for _, e := range group {
			if !claimed[e.ID] && e.Kind == s.Kind {
				pool[e.ID] = e
			}
		}
	}
	if len(pool) == 0 {
		return nil, MatchNew, false
	}

	type scored struct {
		e      *ExistingSymbol
		score  float64
		method MatchMethod
	}
	var ranked []scored
	for _, e := range pool {
		docScore := 0.0
		if s.Documentation != "" && e.Documentation != "" {
			docScore = jaccard(tokenize(s.Documentation), tokenize(e.Documentation))
		}
		nameScore := jaccard(tokenize(s.Signature), tokenize(e.Signature))

		score, method := nameScore, MatchBodySimilarity
		if docScore > score {
			score, method = docScore, MatchDocSimilarity
		}
		if score > 0 {
			ranked = append(ranked, scored{e: e, score: score, method: method})
		}
	}
	if len(ranked) == 0 {
		return nil, MatchNew, false
	}
	sort.Slice(ranked, func(i, j int) bool { return ranked[i].score > ranked[j].score })

	const (
		minScore  = 0.85 // must be highly similar
		minMargin = 0.20 // and clearly better than the runner-up
	)
	if ranked[0].score < minScore {
		return nil, MatchNew, false
	}
	if len(ranked) > 1 && ranked[0].score-ranked[1].score < minMargin {
		return nil, MatchNew, false
	}
	return ranked[0].e, ranked[0].method, true
}

// ambiguous produces a non-merging match. The symbol gets a new identity and
// the caller records POSSIBLY_RENAMED_TO edges rather than merging (spec §12.6).
func ambiguous(s parser.Symbol, candidateID string, cands []*ExistingSymbol) Match {
	ids := make([]string, 0, len(cands))
	for _, c := range cands {
		ids = append(ids, c.ID)
	}
	sort.Strings(ids) // deterministic output for tests and diffs
	return Match{
		Symbol:        s,
		ID:            candidateID,
		Method:        MatchNew,
		Confidence:    confidenceByMethod[MatchNew],
		IsNew:         true,
		Ambiguous:     true,
		AmbiguousWith: ids,
	}
}

func unclaimed(in []*ExistingSymbol, claimed map[string]bool) []*ExistingSymbol {
	var out []*ExistingSymbol
	for _, e := range in {
		if !claimed[e.ID] {
			out = append(out, e)
		}
	}
	return out
}

// containerOf strips the final segment of a qualified name, yielding the
// owning type or package: "wal.Writer.Append" -> "wal.Writer".
func containerOf(qualifiedName string) string {
	if idx := strings.LastIndex(qualifiedName, "."); idx > 0 {
		return qualifiedName[:idx]
	}
	return ""
}

func tokenize(s string) map[string]bool {
	out := map[string]bool{}
	for _, f := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool {
		return !('a' <= r && r <= 'z') && !('0' <= r && r <= '9') && r != '_'
	}) {
		out[f] = true
	}
	return out
}

func jaccard(a, b map[string]bool) float64 {
	if len(a) == 0 || len(b) == 0 {
		return 0
	}
	inter := 0
	for k := range a {
		if b[k] {
			inter++
		}
	}
	union := len(a) + len(b) - inter
	if union == 0 {
		return 0
	}
	return float64(inter) / float64(union)
}
