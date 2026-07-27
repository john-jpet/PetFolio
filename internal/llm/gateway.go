// Package llm turns a retrieved evidence bundle into a grounded answer
// (spec §21).
//
// Two properties are enforced here rather than trusted:
//
//   - The model sees only retrieved evidence. It has no repository access and
//     no tools (spec §21.2, §36.4).
//   - Every citation is validated against that evidence before the answer is
//     returned. Unsupported citations are removed rather than shown (§21.4).
//
// Cost control is also structural: mock is the default mode, live calls require
// an explicit opt-in, and a token budget trips a breaker.
package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
)

// Citation is a reference to one piece of retrieved evidence (spec §21.3).
type Citation struct {
	EvidenceID string `json:"evidence_id"`
	Repository string `json:"repository"`
	File       string `json:"file"`
	StartLine  int    `json:"start_line"`
	EndLine    int    `json:"end_line"`
	Commit     string `json:"commit"`
}

// Answer is the grounded response contract (spec §21.3).
type Answer struct {
	Answer      string     `json:"answer"`
	Citations   []Citation `json:"citations"`
	Entities    []string   `json:"entities"`
	Confidence  float64    `json:"confidence"`
	Limitations []string   `json:"limitations"`

	// Model and Usage are recorded for the cost surface (spec §30.2 LLM metrics).
	Model        string `json:"model"`
	InputTokens  int    `json:"input_tokens"`
	OutputTokens int    `json:"output_tokens"`
	Mode         string `json:"mode"`
	// DroppedCitations counts citations removed by validation. A non-zero value
	// is a hallucination signal worth surfacing rather than hiding.
	DroppedCitations int `json:"dropped_citations"`
}

// EvidenceItem is the gateway's view of one retrieved item. Kept structurally
// independent of the retrieval package so the gateway cannot reach back into
// the graph.
type EvidenceItem struct {
	ID            string
	Type          string
	Title         string
	QualifiedName string
	Repository    string
	Path          string
	StartLine     int
	EndLine       int
	Commit        string
	Excerpt       string
}

// Request is everything the gateway needs to produce an answer.
type Request struct {
	Question      string
	Repository    string
	IndexedCommit string
	Intent        string
	Evidence      []EvidenceItem
	GraphPaths    []string
	// Sufficient reports whether retrieval believed the evidence adequate.
	Sufficient bool
	// Limitations from retrieval, carried into the answer.
	Limitations []string
}

// Provider abstracts the model backend (spec §21.1).
type Provider interface {
	Generate(ctx context.Context, systemPrompt, userPrompt string) (text string, inputTokens, outputTokens int, err error)
	Name() string
	Model() string
}

// InsufficientEvidenceAnswer is the exact refusal text required by spec §21.5.
const InsufficientEvidenceAnswer = "The indexed graph does not contain enough evidence to answer this reliably."

// Gateway builds prompts, calls a provider, and validates the result.
type Gateway struct {
	provider Provider
	mode     string

	// budget is a hard ceiling on cumulative tokens for the process lifetime.
	// It exists because the API key belongs to a person, not an org.
	mu          sync.Mutex
	budget      int
	tokensSpent int
}

// NewGateway constructs a gateway around a provider.
func NewGateway(p Provider, mode string, tokenBudget int) *Gateway {
	return &Gateway{provider: p, mode: mode, budget: tokenBudget}
}

// TokensSpent reports cumulative usage.
func (g *Gateway) TokensSpent() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tokensSpent
}

// BudgetRemaining reports how much of the token budget is left.
func (g *Gateway) BudgetRemaining() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.budget <= 0 {
		return 0
	}
	remaining := g.budget - g.tokensSpent
	if remaining < 0 {
		return 0
	}
	return remaining
}

// Answer produces a grounded answer for a retrieval bundle.
func (g *Gateway) Answer(ctx context.Context, req Request) (*Answer, error) {
	// Refuse before spending anything when retrieval found nothing usable.
	// Substituting general model knowledge here is exactly what §21.5 forbids.
	if !req.Sufficient || len(req.Evidence) == 0 {
		return &Answer{
			Answer:      InsufficientEvidenceAnswer,
			Citations:   []Citation{},
			Entities:    []string{},
			Confidence:  0,
			Limitations: append([]string{"No sufficiently relevant evidence was retrieved."}, req.Limitations...),
			Model:       g.provider.Model(),
			Mode:        g.mode,
		}, nil
	}

	if g.budget > 0 {
		if g.BudgetRemaining() <= 0 {
			return nil, fmt.Errorf("LLM token budget of %d exhausted (spent %d); refusing further calls", g.budget, g.TokensSpent())
		}
	}

	systemPrompt := buildSystemPrompt()
	userPrompt := buildUserPrompt(req)

	text, inTok, outTok, err := g.provider.Generate(ctx, systemPrompt, userPrompt)
	if err != nil {
		return nil, fmt.Errorf("%s provider: %w", g.provider.Name(), err)
	}

	g.mu.Lock()
	g.tokensSpent += inTok + outTok
	g.mu.Unlock()

	answer, err := parseAnswer(text)
	if err != nil {
		return nil, fmt.Errorf("parsing model response: %w", err)
	}

	answer.Model = g.provider.Model()
	answer.InputTokens = inTok
	answer.OutputTokens = outTok
	answer.Mode = g.mode

	validateCitations(answer, req)
	answer.Limitations = append(answer.Limitations, req.Limitations...)
	return answer, nil
}

func buildSystemPrompt() string {
	// The instruction set is deliberately narrow: synthesize the provided
	// evidence, cite it, and say so when it is inadequate.
	return strings.TrimSpace(`
You are PetFolio's answering component. You explain a software engineer's own
code, using ONLY the evidence provided in the user message.

Rules:
1. Use only the supplied evidence. You have no repository access. If the
   evidence does not support a claim, do not make the claim.
2. Cite every substantive claim using the evidence_id values given. Only cite
   evidence_ids that appear in the provided evidence.
3. If the evidence is insufficient to answer the question, say so plainly
   rather than filling the gap with general knowledge about databases,
   storage engines, or programming.
4. Prefer describing what the code actually does over what code like it
   usually does.
5. Be concise and concrete. Reference real symbol names and files.

Respond with a single JSON object and nothing else:
{
  "answer": "<prose answer>",
  "citations": [{"evidence_id": "<id from the evidence>"}],
  "entities": ["<qualified names you referenced>"],
  "confidence": <0.0-1.0>,
  "limitations": ["<anything the evidence could not establish>"]
}`)
}

func buildUserPrompt(req Request) string {
	var sb strings.Builder

	fmt.Fprintf(&sb, "Question: %s\n\n", req.Question)
	fmt.Fprintf(&sb, "Repository: %s\n", req.Repository)
	fmt.Fprintf(&sb, "Indexed commit: %s\n", req.IndexedCommit)
	fmt.Fprintf(&sb, "Detected intent: %s\n\n", req.Intent)

	if len(req.GraphPaths) > 0 {
		sb.WriteString("Graph relationships found:\n")
		for _, p := range req.GraphPaths {
			fmt.Fprintf(&sb, "  %s\n", p)
		}
		sb.WriteString("\n")
	}

	sb.WriteString("Evidence:\n\n")
	for _, e := range req.Evidence {
		fmt.Fprintf(&sb, "--- evidence_id: %s ---\n", e.ID)
		fmt.Fprintf(&sb, "type: %s\n", e.Type)
		if e.QualifiedName != "" {
			fmt.Fprintf(&sb, "name: %s\n", e.QualifiedName)
		}
		if e.Path != "" {
			fmt.Fprintf(&sb, "location: %s:%d-%d\n", e.Path, e.StartLine, e.EndLine)
		}
		fmt.Fprintf(&sb, "content:\n%s\n\n", e.Excerpt)
	}
	return sb.String()
}

// jsonBlockRe extracts a JSON object from a response that may be fenced or
// surrounded by prose.
var jsonBlockRe = regexp.MustCompile("(?s)\\{.*\\}")

func parseAnswer(text string) (*Answer, error) {
	trimmed := strings.TrimSpace(text)
	trimmed = strings.TrimPrefix(trimmed, "```json")
	trimmed = strings.TrimPrefix(trimmed, "```")
	trimmed = strings.TrimSuffix(trimmed, "```")
	trimmed = strings.TrimSpace(trimmed)

	var a Answer
	if err := json.Unmarshal([]byte(trimmed), &a); err == nil {
		return &a, nil
	}

	// Fall back to extracting the first JSON object. A model that wraps its
	// JSON in prose should not fail the request outright.
	if match := jsonBlockRe.FindString(trimmed); match != "" {
		if err := json.Unmarshal([]byte(match), &a); err == nil {
			return &a, nil
		}
	}
	return nil, fmt.Errorf("response was not valid JSON: %.200s", trimmed)
}

// validateCitations enforces spec §21.4.
//
// Every citation must reference evidence that was actually supplied, and its
// file and line range are rewritten from that evidence rather than trusted from
// the model — a model that invents a plausible line number would otherwise
// produce a citation that looks valid and points nowhere.
func validateCitations(a *Answer, req Request) {
	byID := make(map[string]EvidenceItem, len(req.Evidence))
	for _, e := range req.Evidence {
		byID[e.ID] = e
	}

	valid := make([]Citation, 0, len(a.Citations))
	seen := map[string]bool{}
	for _, c := range a.Citations {
		e, ok := byID[c.EvidenceID]
		if !ok {
			a.DroppedCitations++
			continue
		}
		if seen[c.EvidenceID] {
			continue
		}
		seen[c.EvidenceID] = true

		valid = append(valid, Citation{
			EvidenceID: e.ID,
			Repository: e.Repository,
			File:       e.Path,
			StartLine:  e.StartLine,
			EndLine:    e.EndLine,
			Commit:     e.Commit,
		})
	}
	a.Citations = valid

	if a.DroppedCitations > 0 {
		a.Limitations = append(a.Limitations,
			fmt.Sprintf("%d citation(s) referenced evidence that was not retrieved and were removed.", a.DroppedCitations))
		// An answer that cited things it was never given is less trustworthy
		// overall, not just in the dropped parts.
		a.Confidence *= 0.5
	}

	// An answer with no surviving citations is unsupported by construction.
	if len(a.Citations) == 0 && a.Answer != InsufficientEvidenceAnswer {
		a.Limitations = append(a.Limitations,
			"The answer could not be tied to specific retrieved evidence.")
		if a.Confidence > 0.3 {
			a.Confidence = 0.3
		}
	}

	if a.Citations == nil {
		a.Citations = []Citation{}
	}
	if a.Entities == nil {
		a.Entities = []string{}
	}
	if a.Limitations == nil {
		a.Limitations = []string{}
	}
}
