// Package retrieval resolves a question into a ranked, citable evidence bundle
// (spec §20).
//
// The ordering here is the product's core claim: deterministic retrieval runs
// first and the LLM only ever synthesizes what retrieval selected (spec §3.6).
// Nothing in this package calls a model.
package retrieval

import (
	"regexp"
	"strings"
)

// Intent classifies what a question is asking for (spec §20.2).
type Intent string

const (
	IntentProjectOverview           Intent = "project_overview"
	IntentArchitectureExplanation   Intent = "architecture_explanation"
	IntentSymbolLookup              Intent = "symbol_lookup"
	IntentConceptSearch             Intent = "concept_search"
	IntentCrossProjectComparison    Intent = "cross_project_comparison"
	IntentEngineeringHistory        Intent = "engineering_history"
	IntentTechnologyUsage           Intent = "technology_usage"
	IntentSkillEvidence             Intent = "skill_evidence"
	IntentDecisionRationale         Intent = "decision_rationale"
	IntentDependencyTrace           Intent = "dependency_trace"
	IntentImplementationExplanation Intent = "implementation_explanation"
)

// intentRule matches a question against an intent.
//
// Rule-based rather than model-based on purpose: spec §20.5 wants the backend
// to own query planning, and a deterministic classifier is inspectable,
// testable, free, and cannot hallucinate an intent that has no template.
type intentRule struct {
	intent   Intent
	patterns []*regexp.Regexp
	weight   float64
}

func mustCompileAll(exprs ...string) []*regexp.Regexp {
	out := make([]*regexp.Regexp, 0, len(exprs))
	for _, e := range exprs {
		out = append(out, regexp.MustCompile(`(?i)`+e))
	}
	return out
}

var intentRules = []intentRule{
	{
		intent: IntentImplementationExplanation,
		patterns: mustCompileAll(
			`\bhow (does|do|is|are|did)\b`,
			`\bhow .* (work|works|handle|handles|implement|implemented)\b`,
			`\bwalk me through\b`,
			`\bexplain (the )?(implementation|behaviou?r|flow|path)\b`,
		),
		weight: 1.0,
	},
	{
		intent: IntentConceptSearch,
		patterns: mustCompileAll(
			`\bwhere (have|did|do) I\b`,
			`\bwhere is .* (implemented|used|handled)\b`,
			`\bshow (me )?(every|all) (place|instance)\b`,
			// Deliberately excludes "use": "which projects use Go" is a
			// technology question, and leaving "use" here made these two rules
			// overlap on exactly that phrasing.
			`\bwhich (projects?|repos?|repositories) (implement|demonstrate)\b`,
		),
		weight: 1.1,
	},
	{
		intent: IntentSymbolLookup,
		patterns: mustCompileAll(
			`\bwhere is \w+ (defined|declared)\b`,
			`\bwhat (is|does) (the )?\bfunction\b`,
			`\bfind (the )?(function|method|struct|interface|type)\b`,
			`\bdefinition of\b`,
		),
		weight: 1.2,
	},
	{
		intent: IntentArchitectureExplanation,
		patterns: mustCompileAll(
			`\barchitecture\b`,
			`\b(subsystems?|components?|modules?)\b.*\b(structure|organi[sz]ed|layout)\b`,
			`\bhow is .* (structured|organi[sz]ed|laid out)\b`,
			`\bwhat are the (main )?(parts|pieces|packages)\b`,
		),
		weight: 1.0,
	},
	{
		intent: IntentEngineeringHistory,
		patterns: mustCompileAll(
			`\b(evolution|evolved|history|changed over time)\b`,
			`\bwhen (was|did)\b`,
			`\bwho (wrote|authored|changed)\b`,
			`\b(commits?|pull requests?|releases?)\b`,
		),
		weight: 1.0,
	},
	{
		intent: IntentDecisionRationale,
		patterns: mustCompileAll(
			`\bwhy (was|were|did|is)\b`,
			`\b(rationale|reasoning|decision|trade[- ]?offs?)\b`,
			`\bchosen over\b`,
			`\bwhy .* instead of\b`,
		),
		weight: 1.2,
	},
	{
		intent: IntentDependencyTrace,
		patterns: mustCompileAll(
			`\b(depends? on|dependencies|dependency)\b`,
			`\bwhat (uses|imports|calls)\b`,
			`\bwho calls\b`,
		),
		weight: 1.1,
	},
	{
		intent: IntentTechnologyUsage,
		patterns: mustCompileAll(
			`\bwhich (projects?|repos?|repositories) use\b`,
			`\bwhat (technolog|languages?|frameworks?|libraries)\b`,
			`\bbuilt with\b`,
		),
		weight: 1.0,
	},
	{
		intent: IntentSkillEvidence,
		patterns: mustCompileAll(
			`\bevidence (that|of|for)\b`,
			`\bdemonstrates?\b`,
			`\bexperience with\b`,
			`\bprove that I\b`,
		),
		weight: 1.1,
	},
	{
		intent: IntentCrossProjectComparison,
		patterns: mustCompileAll(
			`\bcompare\b`,
			`\bdifference between\b`,
			`\bhow are .* (connected|related)\b`,
			`\bversus\b|\bvs\.?\b`,
		),
		weight: 1.1,
	},
	{
		intent: IntentProjectOverview,
		patterns: mustCompileAll(
			`\bwhat is\b.*\?`,
			`\btell me about\b`,
			`\boverview\b`,
			`\bsummar(y|ise|ize)\b`,
		),
		weight: 0.8,
	},
}

// Classification is the result of intent detection.
type Classification struct {
	Intent     Intent   `json:"intent"`
	Confidence float64  `json:"confidence"`
	Alternates []Intent `json:"alternates,omitempty"`
}

// ClassifyIntent picks the best-matching intent for a question.
//
// Falls back to implementation_explanation, whose traversal is the most general
// (symbol plus its neighbourhood plus documentation) — a reasonable default when
// the phrasing is ambiguous.
func ClassifyIntent(question string) Classification {
	scores := map[Intent]float64{}
	for _, rule := range intentRules {
		for _, p := range rule.patterns {
			if p.MatchString(question) {
				scores[rule.intent] += rule.weight
			}
		}
	}

	if len(scores) == 0 {
		return Classification{Intent: IntentImplementationExplanation, Confidence: 0.3}
	}

	best, bestScore := IntentImplementationExplanation, 0.0
	var total float64
	for intent, score := range scores {
		total += score
		if score > bestScore || (score == bestScore && intent < best) {
			best, bestScore = intent, score
		}
	}

	var alternates []Intent
	for intent, score := range scores {
		if intent != best && score >= bestScore*0.75 {
			alternates = append(alternates, intent)
		}
	}

	confidence := bestScore / total
	if confidence > 1 {
		confidence = 1
	}
	return Classification{Intent: best, Confidence: confidence, Alternates: alternates}
}

var (
	// Identifier-shaped tokens: CamelCase, snake_case, or dotted qualified names.
	identifierRe = regexp.MustCompile(`\b(?:[a-z]+(?:_[a-z0-9]+)+|[A-Z][a-zA-Z0-9]*(?:\.[A-Za-z][A-Za-z0-9]*)+|[a-z]+[A-Z][a-zA-Z0-9]*|[A-Z][a-z]+[A-Z][a-zA-Z0-9]*)\b`)
	// Backtick-quoted spans are explicit code references.
	quotedRe = regexp.MustCompile("`([^`]+)`")
	// Path-shaped tokens.
	pathRe = regexp.MustCompile(`\b[\w.-]+(?:/[\w.-]+)+\b`)
)

// stopWords are excluded from concept-term extraction.
var stopWords = map[string]bool{
	"the": true, "a": true, "an": true, "is": true, "are": true, "was": true,
	"were": true, "does": true, "do": true, "did": true, "how": true, "what": true,
	"where": true, "when": true, "why": true, "who": true, "which": true,
	"in": true, "on": true, "at": true, "to": true, "for": true, "of": true,
	"and": true, "or": true, "but": true, "with": true, "after": true, "before": true,
	"this": true, "that": true, "it": true, "its": true, "i": true, "my": true,
	"me": true, "show": true, "tell": true, "explain": true, "have": true, "has": true,
}

// Mentions are the entity candidates extracted from a question (spec §20.3).
type Mentions struct {
	// Identifiers are likely symbol names, taken from code-shaped tokens.
	Identifiers []string `json:"identifiers"`
	// Paths are file or package references.
	Paths []string `json:"paths"`
	// Terms are content words used for concept and text matching.
	Terms []string `json:"terms"`
}

// ExtractMentions pulls entity candidates out of a question.
//
// Resolution against the real graph happens later; this only proposes.
func ExtractMentions(question string) Mentions {
	var m Mentions
	seen := map[string]bool{}

	add := func(dst *[]string, v string) {
		v = strings.TrimSpace(v)
		if v == "" || seen[strings.ToLower(v)] {
			return
		}
		seen[strings.ToLower(v)] = true
		*dst = append(*dst, v)
	}

	// Backticked spans are the strongest signal, so they are read first and
	// classified by shape.
	for _, match := range quotedRe.FindAllStringSubmatch(question, -1) {
		tok := strings.TrimSuffix(strings.TrimSpace(match[1]), "()")
		if strings.Contains(tok, "/") {
			add(&m.Paths, tok)
		} else {
			add(&m.Identifiers, tok)
		}
	}

	for _, p := range pathRe.FindAllString(question, -1) {
		add(&m.Paths, p)
	}
	for _, id := range identifierRe.FindAllString(question, -1) {
		add(&m.Identifiers, strings.TrimSuffix(id, "()"))
	}

	// Remaining content words drive concept and full-text matching.
	for _, w := range strings.FieldsFunc(strings.ToLower(question), func(r rune) bool {
		return !('a' <= r && r <= 'z') && !('0' <= r && r <= '9') && r != '_'
	}) {
		if len(w) < 3 || stopWords[w] {
			continue
		}
		add(&m.Terms, w)
	}
	return m
}
