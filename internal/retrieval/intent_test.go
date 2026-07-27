package retrieval

import "testing"

// The spec's own canonical questions (§31.5) are the classifier's acceptance
// set: if these do not route to sensible templates, retrieval planning is wrong
// before any traversal runs.
func TestClassifyCanonicalQuestions(t *testing.T) {
	cases := []struct {
		question string
		want     Intent
	}{
		{"How does PetDB recover after crashes?", IntentImplementationExplanation},
		{"Where is idempotency implemented?", IntentConceptSearch},
		{"Why was Go chosen over Rust?", IntentDecisionRationale},
		{"How are jMessage and PetDB connected?", IntentCrossProjectComparison},
		{"Which projects use Go?", IntentTechnologyUsage},
		{"Show me the architecture of PetDB", IntentArchitectureExplanation},
		{"Where is Replay defined?", IntentSymbolLookup},
		{"What evidence shows experience with embedded systems?", IntentSkillEvidence},
		{"Show the evolution of PetDB's storage engine", IntentEngineeringHistory},
		{"What does PetDB depend on?", IntentDependencyTrace},
	}

	for _, tc := range cases {
		got := ClassifyIntent(tc.question)
		if got.Intent != tc.want {
			t.Errorf("ClassifyIntent(%q) = %q, want %q (alternates %v)",
				tc.question, got.Intent, tc.want, got.Alternates)
		}
		if got.Confidence <= 0 {
			t.Errorf("ClassifyIntent(%q) returned zero confidence", tc.question)
		}
	}
}

// An unrecognized question must still route somewhere with a traversal, rather
// than producing no plan at all.
func TestClassifyFallsBackToGeneralTemplate(t *testing.T) {
	got := ClassifyIntent("banana")
	if got.Intent != IntentImplementationExplanation {
		t.Errorf("fallback intent = %q, want implementation_explanation", got.Intent)
	}
	if got.Confidence >= 0.5 {
		t.Errorf("fallback confidence = %v, should be low to signal uncertainty", got.Confidence)
	}
}

func TestClassifyIsDeterministic(t *testing.T) {
	// Map iteration must not leak into the result, or identical questions would
	// plan differently between runs.
	const q = "How does the compaction picker choose tables?"
	first := ClassifyIntent(q)
	for i := 0; i < 50; i++ {
		if got := ClassifyIntent(q); got.Intent != first.Intent {
			t.Fatalf("classification is non-deterministic: %q then %q", first.Intent, got.Intent)
		}
	}
}

func TestExtractMentionsIdentifiers(t *testing.T) {
	m := ExtractMentions("How does DB.recover use writeAheadLog and skip_list?")

	for _, want := range []string{"DB.recover", "writeAheadLog", "skip_list"} {
		if !containsStr(m.Identifiers, want) {
			t.Errorf("Identifiers = %v, want to include %q", m.Identifiers, want)
		}
	}
}

func TestExtractMentionsBacktickedSpans(t *testing.T) {
	// Backticks are the strongest explicit signal and must be honoured even
	// when the token would not otherwise look like an identifier.
	m := ExtractMentions("What does `Open()` do in `internal/wal/wal.go`?")

	if !containsStr(m.Identifiers, "Open") {
		t.Errorf("Identifiers = %v, want Open with trailing () stripped", m.Identifiers)
	}
	if !containsStr(m.Paths, "internal/wal/wal.go") {
		t.Errorf("Paths = %v, want internal/wal/wal.go", m.Paths)
	}
	// A path must not also be filed as an identifier.
	if containsStr(m.Identifiers, "internal/wal/wal.go") {
		t.Error("a path was misclassified as an identifier")
	}
}

func TestExtractMentionsDropsStopWords(t *testing.T) {
	m := ExtractMentions("How does the database recover after a crash?")

	for _, unwanted := range []string{"how", "does", "the", "after"} {
		if containsStr(m.Terms, unwanted) {
			t.Errorf("Terms = %v, should not include stop word %q", m.Terms, unwanted)
		}
	}
	for _, wanted := range []string{"database", "recover", "crash"} {
		if !containsStr(m.Terms, wanted) {
			t.Errorf("Terms = %v, want content word %q", m.Terms, wanted)
		}
	}
}

func TestExtractMentionsDeduplicates(t *testing.T) {
	m := ExtractMentions("recovery recovery RECOVERY")
	count := 0
	for _, term := range m.Terms {
		if term == "recovery" {
			count++
		}
	}
	if count > 1 {
		t.Errorf("Terms = %v, want 'recovery' only once", m.Terms)
	}
}

func TestExtractMentionsEmptyQuestion(t *testing.T) {
	m := ExtractMentions("")
	if len(m.Identifiers) != 0 || len(m.Paths) != 0 || len(m.Terms) != 0 {
		t.Errorf("empty question produced mentions: %+v", m)
	}
}

func containsStr(haystack []string, needle string) bool {
	for _, h := range haystack {
		if h == needle {
			return true
		}
	}
	return false
}
