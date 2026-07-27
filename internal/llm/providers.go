package llm

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"

	"github.com/anthropics/anthropic-sdk-go"
	"github.com/anthropics/anthropic-sdk-go/option"
)

// MockProvider answers from the evidence deterministically, without a network
// call.
//
// This is the default. It exists so the entire pipeline — prompt construction,
// response parsing, citation validation, the API surface, the frontend — can be
// developed and tested at zero cost, and so a stray run can never spend money.
type MockProvider struct{}

// NewMockProvider constructs the offline provider.
func NewMockProvider() *MockProvider { return &MockProvider{} }

// Name identifies the provider.
func (m *MockProvider) Name() string { return "mock" }

// Model reports a synthetic model identifier.
func (m *MockProvider) Model() string { return "mock-deterministic" }

// Generate composes a citation-correct answer by summarizing the evidence it
// was given. It is not intelligent, but it is honest: it only ever cites
// evidence that was actually supplied, which makes it a useful control when
// testing that citation validation works.
func (m *MockProvider) Generate(_ context.Context, _, userPrompt string) (string, int, int, error) {
	ids := evidenceIDRe.FindAllStringSubmatch(userPrompt, -1)

	var citations []map[string]string
	var names []string
	for _, match := range ids {
		citations = append(citations, map[string]string{"evidence_id": match[1]})
		if len(citations) >= 5 {
			break
		}
	}
	for _, match := range evidenceNameRe.FindAllStringSubmatch(userPrompt, -1) {
		names = append(names, match[1])
		if len(names) >= 5 {
			break
		}
	}

	question := "the question"
	if q := questionRe.FindStringSubmatch(userPrompt); len(q) > 1 {
		question = strings.TrimSpace(q[1])
	}

	answer := fmt.Sprintf(
		"[mock answer — no model was called] Retrieval found %d evidence items for %q. "+
			"The most relevant are: %s. Run with LLM_MODE=live for a synthesized answer.",
		len(ids), question, strings.Join(names, ", "))

	payload := map[string]any{
		"answer":      answer,
		"citations":   citations,
		"entities":    names,
		"confidence":  0.5,
		"limitations": []string{"Generated in mock mode; no language model was consulted."},
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return "", 0, 0, err
	}
	// Report zero tokens: nothing was spent, and the metrics surface should
	// reflect that truthfully.
	return string(body), 0, 0, nil
}

var (
	evidenceIDRe   = regexp.MustCompile(`--- evidence_id: (\S+) ---`)
	evidenceNameRe = regexp.MustCompile(`(?m)^name: (.+)$`)
	questionRe     = regexp.MustCompile(`(?m)^Question: (.+)$`)
)

// AnthropicProvider calls the Claude API.
type AnthropicProvider struct {
	client anthropic.Client
	model  string
}

// NewAnthropicProvider constructs a live provider.
func NewAnthropicProvider(apiKey, model string) *AnthropicProvider {
	if model == "" {
		model = string(anthropic.ModelClaudeOpus4_8)
	}
	return &AnthropicProvider{
		client: anthropic.NewClient(option.WithAPIKey(apiKey)),
		model:  model,
	}
}

// Name identifies the provider.
func (a *AnthropicProvider) Name() string { return "anthropic" }

// Model reports the configured model.
func (a *AnthropicProvider) Model() string { return a.model }

// Generate calls the Messages API with the grounded prompt.
func (a *AnthropicProvider) Generate(ctx context.Context, systemPrompt, userPrompt string) (string, int, int, error) {
	resp, err := a.client.Messages.New(ctx, anthropic.MessageNewParams{
		Model:     anthropic.Model(a.model),
		MaxTokens: 4096,
		System: []anthropic.TextBlockParam{
			{Text: systemPrompt},
		},
		Messages: []anthropic.MessageParam{
			anthropic.NewUserMessage(anthropic.NewTextBlock(userPrompt)),
		},
	})
	if err != nil {
		return "", 0, 0, err
	}

	// A safety refusal is a content outcome, not a transport error.
	if resp.StopReason == anthropic.StopReasonRefusal {
		return "", int(resp.Usage.InputTokens), int(resp.Usage.OutputTokens),
			fmt.Errorf("model declined to answer")
	}

	var sb strings.Builder
	for _, block := range resp.Content {
		if text, ok := block.AsAny().(anthropic.TextBlock); ok {
			sb.WriteString(text.Text)
		}
	}
	return sb.String(), int(resp.Usage.InputTokens), int(resp.Usage.OutputTokens), nil
}

// secretPatterns match credential-shaped strings. Applied to every excerpt
// before it can leave the machine (spec §29.4, §29.5).
var secretPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)ghp_[A-Za-z0-9]{20,}`),
	regexp.MustCompile(`(?i)github_pat_[A-Za-z0-9_]{20,}`),
	regexp.MustCompile(`(?i)sk-ant-[A-Za-z0-9\-_]{20,}`),
	regexp.MustCompile(`(?i)\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`(?i)-----BEGIN [A-Z ]*PRIVATE KEY-----`),
	// Assignment-shaped secrets: `api_key = "..."`, `PASSWORD: '...'`.
	regexp.MustCompile(`(?i)\b(api[_-]?key|secret|password|passwd|token|credential)\b\s*[:=]\s*["'][^"']{8,}["']`),
	regexp.MustCompile(`(?i)\beyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`), // JWT
}

// RedactionPlaceholder replaces detected secrets.
const RedactionPlaceholder = "[REDACTED]"

// RedactSecrets removes credential-shaped strings from text.
//
// Applied to evidence excerpts before they reach any hosted provider. Path
// exclusion (spec §29.4) already keeps .env and key files out of the index;
// this catches secrets that were committed into ordinary source, which is the
// case exclusion cannot cover.
func RedactSecrets(text string) (string, int) {
	redactions := 0
	out := text
	for _, p := range secretPatterns {
		out = p.ReplaceAllStringFunc(out, func(match string) string {
			redactions++
			return RedactionPlaceholder
		})
	}
	return out, redactions
}

// RedactEvidence redacts every excerpt in place and reports the total.
func RedactEvidence(items []EvidenceItem) int {
	total := 0
	for i := range items {
		redacted, n := RedactSecrets(items[i].Excerpt)
		items[i].Excerpt = redacted
		total += n
	}
	return total
}
