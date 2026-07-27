package retrieval

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/john-jpet/petfolio/internal/config"
	"github.com/john-jpet/petfolio/internal/gitmirror"
	"github.com/john-jpet/petfolio/internal/registry"
	"github.com/john-jpet/petfolio/internal/search"
)

// Evidence is one citable item handed to the LLM (spec §14.4, §21.2).
//
// Every field a citation needs travels with it: without repository, path,
// line range and commit, an answer cannot be validated against the indexed
// state and §21.4 citation checking has nothing to check.
type Evidence struct {
	ID            string  `json:"evidence_id"`
	Type          string  `json:"type"`
	Title         string  `json:"title"`
	QualifiedName string  `json:"qualified_name,omitempty"`
	Repository    string  `json:"repository"`
	Path          string  `json:"file,omitempty"`
	StartLine     int     `json:"start_line,omitempty"`
	EndLine       int     `json:"end_line,omitempty"`
	Commit        string  `json:"commit,omitempty"`
	Excerpt       string  `json:"excerpt"`
	Score         float64 `json:"score"`
	Confidence    float64 `json:"confidence"`
	// Why records which signals retrieved this item, so a low-quality answer
	// can be debugged without re-running the pipeline.
	Why []string `json:"why"`
}

// Bundle is the assembled result of retrieval (spec §20.1).
type Bundle struct {
	Question         string         `json:"question"`
	Classification   Classification `json:"classification"`
	Mentions         Mentions       `json:"mentions"`
	Repository       string         `json:"repository"`
	IndexedCommit    string         `json:"indexed_commit"`
	ResolvedEntities []string       `json:"resolved_entities"`
	GraphPaths       []GraphPath    `json:"graph_paths"`
	Evidence         []Evidence     `json:"evidence"`
	// Limitations explain gaps in the evidence, and feed the answer's own
	// limitations field (spec §21.3).
	Limitations []string `json:"limitations"`
	// Sufficient reports whether enough evidence was found to attempt an
	// answer at all (spec §21.5).
	Sufficient     bool `json:"sufficient"`
	EstimatedChars int  `json:"estimated_chars"`
}

// Options tunes retrieval.
type Options struct {
	MaxEvidence int
	// MaxChars bounds the assembled context (spec §20.8).
	MaxChars int
	// MaxExcerptLines caps a single excerpt so one large function cannot
	// consume the whole budget.
	MaxExcerptLines int
}

// DefaultOptions returns sensible retrieval limits.
func DefaultOptions() Options {
	return Options{MaxEvidence: 12, MaxChars: 24000, MaxExcerptLines: 60}
}

// Engine runs the retrieval pipeline.
type Engine struct {
	cfg       *config.Config
	reg       *registry.Registry
	traverser *Traverser
	searcher  *search.Searcher
}

// NewEngine constructs a retrieval engine.
func NewEngine(cfg *config.Config, reg *registry.Registry, t *Traverser, s *search.Searcher) *Engine {
	return &Engine{cfg: cfg, reg: reg, traverser: t, searcher: s}
}

// Retrieve resolves a question into an evidence bundle.
//
// The order is fixed by spec §20.1 and matters: classify, extract mentions,
// resolve entities, traverse deterministically, then add semantic recall — so
// structural relevance anchors the result and vector search fills gaps, rather
// than similarity alone deciding what the answer is about.
func (e *Engine) Retrieve(ctx context.Context, repo *registry.Repository, repoGraphID, question string, opts Options) (*Bundle, error) {
	if opts.MaxEvidence == 0 {
		opts = DefaultOptions()
	}

	bundle := &Bundle{
		Question:       question,
		Classification: ClassifyIntent(question),
		Mentions:       ExtractMentions(question),
		Repository:     repo.FullName(),
	}
	if repo.IndexedCommit != nil {
		bundle.IndexedCommit = *repo.IndexedCommit
	}
	if bundle.IndexedCommit == "" {
		bundle.Limitations = append(bundle.Limitations,
			"This repository has not been indexed yet, so no evidence is available.")
		return bundle, nil
	}

	scored := map[string]*Evidence{}
	seedIDs := []string{}

	record := func(h GraphHit, base float64, why string) {
		if h.EntityID == "" {
			return
		}
		ev, ok := scored[h.EntityID]
		if !ok {
			ev = &Evidence{
				ID:            h.EntityID,
				Type:          h.EntityType,
				Title:         displayTitle(h),
				QualifiedName: h.QualifiedName,
				Repository:    repo.FullName(),
				Path:          h.Path,
				StartLine:     h.StartLine,
				EndLine:       h.EndLine,
				Commit:        firstNonEmpty(h.Commit, bundle.IndexedCommit),
				Excerpt:       h.Description,
				Confidence:    h.Confidence,
			}
			scored[h.EntityID] = ev
		}
		// Graph distance decays relevance: a direct hit outranks a neighbour
		// of a neighbour (spec §20.7 "graph distance").
		decay := 1.0 / float64(1+h.Distance)
		ev.Score += base * decay * clamp(h.Confidence, 0.1, 1.0)
		ev.Why = appendUnique(ev.Why, why)
	}

	// --- Deterministic traversal (spec §20.4) ---
	symbolSeeds, err := e.traverser.SeedSymbols(ctx, repoGraphID, bundle.Mentions.Identifiers, 10)
	if err != nil {
		return nil, err
	}
	for _, h := range symbolSeeds {
		record(h, 3.0, "named in question")
		seedIDs = append(seedIDs, h.EntityID)
	}

	fileSeeds, err := e.traverser.SeedFiles(ctx, repoGraphID, bundle.Mentions.Paths, 5)
	if err != nil {
		return nil, err
	}
	var fileIDs []string
	for _, h := range fileSeeds {
		record(h, 2.5, "path named in question")
		fileIDs = append(fileIDs, h.EntityID)
	}

	// --- Semantic and lexical recall (spec §20.6) ---
	hits, err := e.searcher.Hybrid(ctx, question, search.HybridOptions{
		RepositoryUUID: repo.ID,
		Limit:          opts.MaxEvidence * 2,
	})
	if err != nil {
		return nil, err
	}

	searchIDs := make([]string, 0, len(hits))
	// Sufficiency is judged on the best *semantic* similarity, tracked across
	// the whole result set rather than read off the top composite hit — the
	// leading hit is often text-only and carries no vector score at all.
	//
	// Cosine similarity is the only channel here with absolute meaning: it does
	// not depend on what else was retrieved. Measured on this corpus, on-topic
	// questions peak around 0.60-0.65 and unrelated ones below 0.20.
	var bestVectorScore float64
	for _, h := range hits {
		searchIDs = append(searchIDs, h.EntityID)
		if h.VectorScore > bestVectorScore {
			bestVectorScore = h.VectorScore
		}
	}
	hydrated, err := e.traverser.EntitiesByID(ctx, searchIDs)
	if err != nil {
		return nil, err
	}
	for _, h := range hits {
		gh, ok := hydrated[h.EntityID]
		if !ok {
			// Indexed for search but absent from the graph — skip rather than
			// emit evidence that cannot be cited.
			continue
		}
		gh.Distance = 0
		// Search scores are in [0,1]; scale so a strong search hit is
		// comparable to a named-entity seed but does not outrank one.
		record(gh, 2.0*h.Score, "matched question text")
		if h.Channel == "hybrid" {
			record(gh, 0.3, "matched both text and meaning")
		}
		if len(seedIDs) == 0 && h.EntityType == search.EntitySymbol {
			// With no explicit identifier in the question, top search hits
			// become the traversal seeds.
			seedIDs = append(seedIDs, h.EntityID)
		}
	}
	if len(seedIDs) > 5 {
		seedIDs = seedIDs[:5]
	}

	// --- Evidence expansion (spec §20.1) ---
	switch bundle.Classification.Intent {
	case IntentArchitectureExplanation, IntentProjectOverview:
		pkgs, err := e.traverser.ArchitectureOverview(ctx, repoGraphID, 12)
		if err != nil {
			return nil, err
		}
		for _, h := range pkgs {
			record(h, 1.5, "repository structure")
		}

	case IntentEngineeringHistory:
		commits, err := e.traverser.CommitsTouching(ctx, seedIDs, 10)
		if err != nil {
			return nil, err
		}
		for _, h := range commits {
			record(h, 1.5, "commit history")
		}
	}

	if len(seedIDs) > 0 {
		neighbours, paths, err := e.traverser.ExpandSymbolNeighbourhood(ctx, seedIDs, 25)
		if err != nil {
			return nil, err
		}
		for _, h := range neighbours {
			record(h, 1.0, "connected in the call graph")
		}
		bundle.GraphPaths = paths

		docs, err := e.traverser.DocumentationFor(ctx, seedIDs, 8)
		if err != nil {
			return nil, err
		}
		for _, h := range docs {
			record(h, 1.8, "documentation")
		}
	}

	if len(fileIDs) > 0 {
		structure, err := e.traverser.FileStructure(ctx, fileIDs, 20)
		if err != nil {
			return nil, err
		}
		for _, h := range structure {
			record(h, 1.2, "defined in a named file")
		}
	}

	// --- Rank, excerpt, and enforce the budget (spec §20.7, §20.8) ---
	ranked := make([]Evidence, 0, len(scored))
	for _, ev := range scored {
		ranked = append(ranked, *ev)
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Score != ranked[j].Score {
			return ranked[i].Score > ranked[j].Score
		}
		return ranked[i].ID < ranked[j].ID // deterministic ties
	})

	bundle.Evidence = e.assemble(ctx, repo, ranked, opts, bundle)
	for _, ev := range bundle.Evidence {
		bundle.ResolvedEntities = append(bundle.ResolvedEntities, ev.ID)
	}

	// Normalize empty collections to non-nil so they serialize as [] rather
	// than null. A nil slice reaching a JSON client as null is a real hazard:
	// it crashed the frontend on the first question that produced no call-graph
	// paths, because `null.length` throws where `[].length` is simply 0.
	if bundle.Evidence == nil {
		bundle.Evidence = []Evidence{}
	}
	if bundle.GraphPaths == nil {
		bundle.GraphPaths = []GraphPath{}
	}
	if bundle.ResolvedEntities == nil {
		bundle.ResolvedEntities = []string{}
	}
	if bundle.Limitations == nil {
		bundle.Limitations = []string{}
	}

	bundle.Sufficient = e.assessSufficiency(bundle, bestVectorScore, len(symbolSeeds)+len(fileSeeds))
	if !bundle.Sufficient {
		bundle.Limitations = append(bundle.Limitations,
			"The indexed graph does not contain enough evidence to answer this reliably.")
	}
	return bundle, nil
}

// MinSemanticRelevance is the cosine similarity below which retrieval is
// treated as having found nothing genuinely relevant.
//
// Calibrated on measured behaviour rather than guessed: questions about the
// indexed repository peak at 0.60-0.65, while unrelated questions peak below
// 0.20. 0.35 sits in the empty band between them, so it tolerates a weaker
// on-topic phrasing without admitting noise.
const MinSemanticRelevance = 0.35

// assessSufficiency decides whether an answer should be attempted at all
// (spec §21.5, §32.3).
//
// Two independent grounds qualify:
//
//   - The question named something that actually exists in this repository.
//     An exact entity match is strong evidence the question is on-topic even
//     if the surrounding prose retrieves poorly.
//   - Semantic similarity cleared an absolute floor.
//
// Neither the evidence count nor the composite score is used. Vector search
// returns its k nearest neighbours regardless of distance, so "we got twelve
// results" says nothing about relevance; and the composite score mixes in
// traversal bonuses that accumulate on whatever happened to be retrieved.
// Both flaws let an unrelated question fill the evidence budget and look
// answerable.
func (e *Engine) assessSufficiency(bundle *Bundle, bestVectorScore float64, exactEntityMatches int) bool {
	if len(bundle.Evidence) == 0 {
		return false
	}
	if exactEntityMatches > 0 {
		return true
	}
	return bestVectorScore >= MinSemanticRelevance
}

// assemble fills in source excerpts and applies the context budget.
func (e *Engine) assemble(ctx context.Context, repo *registry.Repository, ranked []Evidence, opts Options, bundle *Bundle) []Evidence {
	mirror := gitmirror.Open(e.cfg.RepoMirrorPath(repo.ID), e.cfg.GitHubToken)

	out := make([]Evidence, 0, opts.MaxEvidence)
	used := 0
	seenSpan := map[string]bool{}
	truncated := 0

	for _, ev := range ranked {
		if len(out) >= opts.MaxEvidence || used >= opts.MaxChars {
			truncated++
			continue
		}

		// Deduplicate overlapping spans: the same function reached by two
		// different signals is one piece of evidence, not two (spec §20.8).
		spanKey := fmt.Sprintf("%s:%d-%d", ev.Path, ev.StartLine, ev.EndLine)
		if ev.Path != "" && ev.StartLine > 0 && seenSpan[spanKey] {
			continue
		}
		seenSpan[spanKey] = true

		if ev.Path != "" && ev.StartLine > 0 && ev.Commit != "" {
			if excerpt, err := readExcerpt(ctx, mirror, ev.Commit, ev.Path, ev.StartLine, ev.EndLine, opts.MaxExcerptLines); err == nil && excerpt != "" {
				ev.Excerpt = excerpt
			}
		}
		ev.Excerpt = strings.TrimSpace(ev.Excerpt)
		if ev.Excerpt == "" {
			continue // nothing citable
		}

		if used+len(ev.Excerpt) > opts.MaxChars {
			truncated++
			continue
		}
		used += len(ev.Excerpt)
		out = append(out, ev)
	}

	bundle.EstimatedChars = used
	if truncated > 0 {
		bundle.Limitations = append(bundle.Limitations,
			fmt.Sprintf("%d further candidate items were omitted to stay within the context budget.", truncated))
	}
	return out
}

// readExcerpt pulls the real source span from the mirror at the indexed commit.
//
// Read from git rather than stored in the graph so excerpts are always exactly
// what the cited commit contained, and so the graph does not duplicate source.
func readExcerpt(ctx context.Context, m *gitmirror.Mirror, commit, path string, startLine, endLine, maxLines int) (string, error) {
	content, err := m.ReadFile(ctx, commit, path)
	if err != nil {
		return "", err
	}
	lines := strings.Split(strings.ReplaceAll(string(content), "\r\n", "\n"), "\n")

	if startLine < 1 {
		startLine = 1
	}
	if endLine < startLine {
		endLine = startLine
	}
	if startLine > len(lines) {
		return "", fmt.Errorf("start line %d beyond file length %d", startLine, len(lines))
	}
	if endLine > len(lines) {
		endLine = len(lines)
	}
	if endLine-startLine+1 > maxLines {
		endLine = startLine + maxLines - 1
	}
	return strings.Join(lines[startLine-1:endLine], "\n"), nil
}

func displayTitle(h GraphHit) string {
	if h.QualifiedName != "" {
		return h.QualifiedName
	}
	if h.Name != "" {
		return h.Name
	}
	return h.Path
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func appendUnique(list []string, v string) []string {
	for _, existing := range list {
		if existing == v {
			return list
		}
	}
	return append(list, v)
}

func clamp(v, lo, hi float64) float64 {
	if v < lo {
		return lo
	}
	if v > hi {
		return hi
	}
	return v
}
