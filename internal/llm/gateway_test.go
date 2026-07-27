package llm

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// scriptedProvider returns a fixed response, so citation validation can be
// tested against deliberately bad model output (spec §31.6 mocks the LLM for
// exactly this).
type scriptedProvider struct {
	response string
	err      error
	inTok    int
	outTok   int
	calls    int
	lastUser string
}

func (s *scriptedProvider) Name() string  { return "scripted" }
func (s *scriptedProvider) Model() string { return "scripted-model" }
func (s *scriptedProvider) Generate(_ context.Context, _, userPrompt string) (string, int, int, error) {
	s.calls++
	s.lastUser = userPrompt
	if s.err != nil {
		return "", 0, 0, s.err
	}
	return s.response, s.inTok, s.outTok, nil
}

func sampleRequest() Request {
	return Request{
		Question:      "How does PetDB recover after crashes?",
		Repository:    "john-jpet/PetDB",
		IndexedCommit: "c95daa47",
		Intent:        "implementation_explanation",
		Sufficient:    true,
		Evidence: []EvidenceItem{
			{
				ID: "sym:1", Type: "method", QualifiedName: "petdb.DB.recover",
				Repository: "john-jpet/PetDB", Path: "recovery.go",
				StartLine: 38, EndLine: 171, Commit: "c95daa47",
				Excerpt: "func (d *DB) recover() error { ... }",
			},
			{
				ID: "sym:2", Type: "function", QualifiedName: "wal.Replay",
				Repository: "john-jpet/PetDB", Path: "internal/wal/reader.go",
				StartLine: 19, EndLine: 74, Commit: "c95daa47",
				Excerpt: "func Replay(...) error { ... }",
			},
		},
	}
}

// The core §21.4 guarantee: a citation to evidence that was never supplied must
// be removed, not shown to the user.
func TestUnsupportedCitationsAreDropped(t *testing.T) {
	p := &scriptedProvider{response: `{
		"answer": "PetDB replays the WAL.",
		"citations": [
			{"evidence_id": "sym:1"},
			{"evidence_id": "sym:999-hallucinated"}
		],
		"entities": ["petdb.DB.recover"],
		"confidence": 0.9,
		"limitations": []
	}`}
	g := NewGateway(p, "test", 0)

	ans, err := g.Answer(context.Background(), sampleRequest())
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}

	if len(ans.Citations) != 1 {
		t.Fatalf("got %d citations, want 1 surviving", len(ans.Citations))
	}
	if ans.Citations[0].EvidenceID != "sym:1" {
		t.Errorf("surviving citation = %q, want sym:1", ans.Citations[0].EvidenceID)
	}
	if ans.DroppedCitations != 1 {
		t.Errorf("DroppedCitations = %d, want 1", ans.DroppedCitations)
	}
	// A fabricated citation must reduce trust in the whole answer.
	if ans.Confidence >= 0.9 {
		t.Errorf("confidence = %v, should be penalized after a dropped citation", ans.Confidence)
	}
	if len(ans.Limitations) == 0 {
		t.Error("dropping a citation should be surfaced as a limitation")
	}
}

// Line ranges come from the evidence, never from the model, so a plausible-
// looking but invented range cannot reach the user.
func TestCitationLocationsComeFromEvidence(t *testing.T) {
	p := &scriptedProvider{response: `{
		"answer": "See the recovery path.",
		"citations": [{"evidence_id": "sym:1", "file": "wrong.go", "start_line": 9999, "end_line": 10000}],
		"confidence": 0.8
	}`}
	g := NewGateway(p, "test", 0)

	ans, err := g.Answer(context.Background(), sampleRequest())
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if len(ans.Citations) != 1 {
		t.Fatalf("got %d citations, want 1", len(ans.Citations))
	}
	c := ans.Citations[0]
	if c.File != "recovery.go" || c.StartLine != 38 || c.EndLine != 171 {
		t.Errorf("citation location = %s:%d-%d, want recovery.go:38-171 from the evidence",
			c.File, c.StartLine, c.EndLine)
	}
	if c.Commit != "c95daa47" {
		t.Errorf("citation commit = %q, want the indexed commit", c.Commit)
	}
}

// §21.5: insufficient evidence must produce the explicit refusal, and must not
// spend a call to discover that.
func TestInsufficientEvidenceRefusesWithoutCallingProvider(t *testing.T) {
	p := &scriptedProvider{response: `{"answer":"should never be used"}`}
	g := NewGateway(p, "test", 0)

	req := sampleRequest()
	req.Sufficient = false

	ans, err := g.Answer(context.Background(), req)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if ans.Answer != InsufficientEvidenceAnswer {
		t.Errorf("answer = %q, want the exact §21.5 refusal text", ans.Answer)
	}
	if p.calls != 0 {
		t.Errorf("provider was called %d times; refusal must not cost a request", p.calls)
	}
	if ans.Confidence != 0 {
		t.Errorf("confidence = %v, want 0 for a refusal", ans.Confidence)
	}
}

func TestEmptyEvidenceRefuses(t *testing.T) {
	p := &scriptedProvider{response: `{"answer":"nope"}`}
	g := NewGateway(p, "test", 0)

	req := sampleRequest()
	req.Evidence = nil

	ans, err := g.Answer(context.Background(), req)
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if ans.Answer != InsufficientEvidenceAnswer {
		t.Errorf("answer = %q, want the refusal", ans.Answer)
	}
}

// An answer with no valid citations is unsupported by construction and must be
// marked as such (spec §21.4 "claims without supporting evidence").
func TestAnswerWithNoValidCitationsIsFlagged(t *testing.T) {
	p := &scriptedProvider{response: `{
		"answer": "Databases generally use write-ahead logs.",
		"citations": [],
		"confidence": 0.95
	}`}
	g := NewGateway(p, "test", 0)

	ans, err := g.Answer(context.Background(), sampleRequest())
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if ans.Confidence > 0.3 {
		t.Errorf("confidence = %v, want it capped for an uncited answer", ans.Confidence)
	}
	joined := strings.Join(ans.Limitations, " ")
	if !strings.Contains(joined, "could not be tied") {
		t.Errorf("limitations = %v, want a note that the answer is uncited", ans.Limitations)
	}
}

// The prompt must contain only retrieved evidence — this is the structural
// guarantee behind §21.2 and §36.4.
func TestPromptContainsOnlyProvidedEvidence(t *testing.T) {
	p := &scriptedProvider{response: `{"answer":"ok","citations":[{"evidence_id":"sym:1"}],"confidence":0.7}`}
	g := NewGateway(p, "test", 0)

	if _, err := g.Answer(context.Background(), sampleRequest()); err != nil {
		t.Fatalf("Answer: %v", err)
	}

	for _, want := range []string{"sym:1", "sym:2", "petdb.DB.recover", "recovery.go"} {
		if !strings.Contains(p.lastUser, want) {
			t.Errorf("prompt is missing %q", want)
		}
	}
	// Nothing resembling repository access should be offered.
	for _, forbidden := range []string{"tool_use", "read_file", "list_directory"} {
		if strings.Contains(p.lastUser, forbidden) {
			t.Errorf("prompt exposed a repository-access affordance: %q", forbidden)
		}
	}
}

func TestTokenBudgetTripsBreaker(t *testing.T) {
	p := &scriptedProvider{
		response: `{"answer":"ok","citations":[{"evidence_id":"sym:1"}],"confidence":0.7}`,
		inTok:    600, outTok: 600,
	}
	g := NewGateway(p, "test", 1000) // budget below one call's cost

	if _, err := g.Answer(context.Background(), sampleRequest()); err != nil {
		t.Fatalf("first call should succeed: %v", err)
	}
	if got := g.TokensSpent(); got != 1200 {
		t.Errorf("TokensSpent = %d, want 1200", got)
	}

	// Budget is now exhausted; the next call must refuse rather than spend.
	_, err := g.Answer(context.Background(), sampleRequest())
	if err == nil {
		t.Fatal("expected the exhausted budget to block a second call")
	}
	if !strings.Contains(err.Error(), "budget") {
		t.Errorf("error should name the budget, got: %v", err)
	}
	if p.calls != 1 {
		t.Errorf("provider called %d times, want 1 — the breaker must prevent the second", p.calls)
	}
}

func TestProviderErrorSurfaces(t *testing.T) {
	p := &scriptedProvider{err: errors.New("connection refused")}
	g := NewGateway(p, "test", 0)

	if _, err := g.Answer(context.Background(), sampleRequest()); err == nil {
		t.Fatal("provider errors must propagate so callers can fall back to evidence (spec §28.6)")
	}
}

func TestParsesFencedJSON(t *testing.T) {
	p := &scriptedProvider{response: "```json\n{\"answer\":\"fenced\",\"citations\":[{\"evidence_id\":\"sym:1\"}],\"confidence\":0.6}\n```"}
	g := NewGateway(p, "test", 0)

	ans, err := g.Answer(context.Background(), sampleRequest())
	if err != nil {
		t.Fatalf("fenced JSON should parse: %v", err)
	}
	if ans.Answer != "fenced" {
		t.Errorf("answer = %q", ans.Answer)
	}
}

func TestParsesJSONWrappedInProse(t *testing.T) {
	p := &scriptedProvider{response: "Here is my answer:\n{\"answer\":\"extracted\",\"citations\":[],\"confidence\":0.5}\nHope that helps."}
	g := NewGateway(p, "test", 0)

	ans, err := g.Answer(context.Background(), sampleRequest())
	if err != nil {
		t.Fatalf("JSON wrapped in prose should still parse: %v", err)
	}
	if ans.Answer != "extracted" {
		t.Errorf("answer = %q, want extracted", ans.Answer)
	}
}

func TestUnparseableResponseErrors(t *testing.T) {
	p := &scriptedProvider{response: "I cannot produce JSON today."}
	g := NewGateway(p, "test", 0)

	if _, err := g.Answer(context.Background(), sampleRequest()); err == nil {
		t.Fatal("a non-JSON response must be an error, not a silently empty answer")
	}
}

// The mock provider is the default path, so its output must satisfy the same
// citation contract as a real model.
func TestMockProviderProducesValidCitations(t *testing.T) {
	g := NewGateway(NewMockProvider(), "mock", 0)

	ans, err := g.Answer(context.Background(), sampleRequest())
	if err != nil {
		t.Fatalf("Answer: %v", err)
	}
	if len(ans.Citations) == 0 {
		t.Fatal("mock provider should cite the evidence it was given")
	}
	if ans.DroppedCitations != 0 {
		t.Errorf("mock provider produced %d invalid citations", ans.DroppedCitations)
	}
	if ans.InputTokens != 0 || ans.OutputTokens != 0 {
		t.Errorf("mock mode must report zero tokens, got in=%d out=%d", ans.InputTokens, ans.OutputTokens)
	}
	if g.TokensSpent() != 0 {
		t.Errorf("mock mode must not consume budget, spent %d", g.TokensSpent())
	}
}
