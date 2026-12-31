package knowledgerepair

import (
	"encoding/json"
	"testing"
)

func TestReviewableFeedbackOriginal(t *testing.T) {
	for _, test := range []struct {
		name, answer   string
		wantRefusal    string
		wantReferences int
	}{
		{name: "refusal", answer: `{"text":"I can't answer", "refusal_reason":"context_required"}`, wantRefusal: "context_required"},
		{name: "unknown reason", answer: `{"refusal_reason":"unrecognized"}`},
		{name: "sensitive refusal", answer: `{"refusal_reason":"sensitive_content"}`},
		{name: "legacy bare answer", answer: `"Ten days."`},
		{name: "legacy answer without exact citations", answer: `{"text":"Ten days."}`},
		{name: "expired snapshot", answer: `null`},
		{name: "unusable reference", answer: `{"original_citations":[{"doc_id":"manual"}]}`},
		{name: "sensitive reference", answer: `{"original_citations":[{"doc_id":"13800138000","chunk_id":"hidden"}]}`},
		{name: "identity only", wantReferences: 1,
			answer: `{"text":"Ten days.","original_citations":[{"doc_id":"manual-a","chunk_id":"manual-a_0001","content":"Private excerpt"}]}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			original, reviewable := reviewableFeedbackOriginal(json.RawMessage(test.answer))
			if reviewable != (test.wantRefusal != "") {
				t.Fatalf("reviewable = %v, original = %+v", reviewable, original)
			}
			if test.wantRefusal == "" && test.wantReferences == 0 {
				if original != nil {
					t.Fatalf("unexpected original: %+v", original)
				}
				return
			}
			if original == nil || original.RefusalReason != test.wantRefusal || len(original.Citations) != test.wantReferences {
				t.Fatalf("unexpected original: %+v", original)
			}
		})
	}
}
