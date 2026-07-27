package retrieval

import "testing"

// Guards the §21.5 / §32.3 behaviour that regressed once already: an unrelated
// question must not look answerable just because retrieval returned its k
// nearest neighbours.
func TestAssessSufficiency(t *testing.T) {
	e := &Engine{}
	withEvidence := &Bundle{Evidence: []Evidence{{ID: "a"}, {ID: "b"}}}

	cases := []struct {
		name        string
		bundle      *Bundle
		bestVector  float64
		exactMatch  int
		wantSuffice bool
	}{
		{
			name:   "no evidence at all",
			bundle: &Bundle{}, bestVector: 0.9, exactMatch: 3,
			wantSuffice: false,
		},
		{
			name:   "question named a real symbol",
			bundle: withEvidence, bestVector: 0.05, exactMatch: 1,
			// An exact entity match is grounds on its own: the question is
			// demonstrably about something in this repository even if the
			// surrounding prose retrieves poorly.
			wantSuffice: true,
		},
		{
			name:   "strong semantic match, measured on-topic range",
			bundle: withEvidence, bestVector: 0.62, exactMatch: 0,
			wantSuffice: true,
		},
		{
			name:   "weak semantic match, measured off-topic range",
			bundle: withEvidence, bestVector: 0.17, exactMatch: 0,
			wantSuffice: false,
		},
		{
			name:   "vector channel returned nothing",
			bundle: withEvidence, bestVector: 0.0, exactMatch: 0,
			wantSuffice: false,
		},
		{
			name:   "exactly at the threshold",
			bundle: withEvidence, bestVector: MinSemanticRelevance, exactMatch: 0,
			wantSuffice: true,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := e.assessSufficiency(tc.bundle, tc.bestVector, tc.exactMatch)
			if got != tc.wantSuffice {
				t.Errorf("assessSufficiency(vector=%v, exact=%d) = %v, want %v",
					tc.bestVector, tc.exactMatch, got, tc.wantSuffice)
			}
		})
	}
}

// The threshold must sit in the empty band between the measured on-topic and
// off-topic ranges. If someone retunes it outside that band, this fails.
func TestThresholdSeparatesMeasuredRanges(t *testing.T) {
	const (
		observedOffTopicMax = 0.20 // capital of France, pizza toppings
		observedOnTopicMin  = 0.60 // compaction, recovery, bloom filter
	)
	if MinSemanticRelevance <= observedOffTopicMax {
		t.Errorf("MinSemanticRelevance = %v, at or below the observed off-topic ceiling %v — noise would be admitted",
			MinSemanticRelevance, observedOffTopicMax)
	}
	if MinSemanticRelevance >= observedOnTopicMin {
		t.Errorf("MinSemanticRelevance = %v, at or above the observed on-topic floor %v — real questions would be refused",
			MinSemanticRelevance, observedOnTopicMin)
	}
}
