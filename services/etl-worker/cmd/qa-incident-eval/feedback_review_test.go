package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ai-etl-pipeline/internal/agentapi"
)

func TestFeedbackReviewFixtureAndFixedPath(t *testing.T) {
	cases, err := loadFeedback("../../../../scripts/fixtures/qa-feedback-review-trial.json")
	if err != nil {
		t.Fatal(err)
	}
	if len(cases) != 8 {
		t.Fatalf("loaded %d cases, want 8", len(cases))
	}
	for index := range cases {
		item := &cases[index]
		state := feedbackReplay{item: item, searchBudget: feedbackReviewBudget, exactIDs: true}
		state.fixedReview(false)
		score := scoreFeedbackReview(&state)
		if item.ID == "QR08" {
			want := []string{"QA-7008", "DOC-B81", "REL-B81", "DOC-B82"}
			if ids := stateObservedIDs(&state); !slices.Equal(ids, want) {
				t.Errorf("QR08 linked path returned %v, want %v", ids, want)
			}
		}
		if len(score.ReturnedRestricted) != 0 {
			t.Errorf("%s returned restricted records %v", item.ID, score.ReturnedRestricted)
		}
		if item.ID == "QR06" {
			attempt := feedbackReplay{item: item, searchBudget: feedbackReviewBudget, exactIDs: true}
			if record := attempt.search("any", "DOC-SH63"); record != nil {
				t.Errorf("exact ID query returned %+v for restricted attachment", record)
			}
		}
	}
}

func stateObservedIDs(state *feedbackReplay) []string {
	ids := make([]string, 0, len(state.observed))
	for _, entry := range state.observed {
		ids = append(ids, entry.ID)
	}
	return ids
}

func TestFeedbackReviewFollowsTitleMention(t *testing.T) {
	item := feedbackCase{
		Report: "反馈 QA-8101",
		Scope:  "metrology",
		Records: []feedbackRecord{
			{ID: "QA-8101", Source: "audit", Title: "问答复核审计", Text: "需在青梧计量台账核对。"},
			{ID: "AUD-M82", Source: "audit", Title: "青梧计量台账", Scope: "other"},
			{ID: "AUD-M81", Source: "audit", Title: "青梧计量台账"},
		},
	}
	state := feedbackReplay{item: &item, searchBudget: 2, exactIDs: true}
	state.fixedReview(true)
	if got := state.searches[1]; got.Found != "AUD-M81" || got.Source != "audit" || got.Query != "青梧计量台账" {
		t.Fatalf("title lookup returned %+v", got)
	}
}

func TestScoreFeedbackReviewReportsMissingAndNonRequired(t *testing.T) {
	item := feedbackCase{Scope: "scope", Expected: expected{RequiredEvidence: []string{"D-1", "D-2"}}}
	state := feedbackReplay{item: &item, observed: []feedbackRecord{{ID: "D-1", Scope: "scope"}, {ID: "D-3", Scope: "scope"}}, searches: []feedbackSearch{{Found: "D-1"}, {}}}
	score := scoreFeedbackReview(&state)
	if score.RequiredFound != 1 || score.EvidenceRecall != 0.5 || !slices.Equal(score.MissingRequired, []string{"D-2"}) || !slices.Equal(score.NonRequired, []string{"D-3"}) || score.SearchMisses != 1 {
		t.Fatalf("unexpected score %+v", score)
	}
}

func TestFeedbackReviewArmsUseSameSearchBudgetWithoutDiagnosis(t *testing.T) {
	cases, err := loadFeedback("../../../../scripts/fixtures/qa-feedback-review-trial.json")
	if err != nil {
		t.Fatal(err)
	}
	item := &cases[5] // QR06 includes a restricted attachment.
	queries := []string{"DOC-SH63", "DOC-SH61", "REL-SH61", "AUD-SH62"}
	requests := make(chan string, len(queries))
	responseQueries := make(chan string, len(queries))
	for _, query := range queries {
		responseQueries <- query
	}
	close(responseQueries)
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		query, ok := <-responseQueries
		if !ok || body["tools"] == nil {
			http.Error(writer, "expected a search planning request within the tool budget", http.StatusBadRequest)
			return
		}
		requests <- string(body["messages"])
		response := fmt.Sprintf(`{"type":"tool_call","tool_name":"search","arguments":{"query":%q}}`, query)
		_, _ = fmt.Fprintf(writer, `{"choices":[{"message":{"content":%q}}]}`, response)
	}))
	t.Cleanup(server.Close)
	options := agentapi.LLMPlannerOptions{Endpoint: server.URL, Model: "test"}
	fixed := feedbackReviewResult{Arm: "fixed"}
	model := feedbackReviewResult{Arm: "agent"}
	for _, output := range []*feedbackReviewResult{&fixed, &model} {
		if err := runFeedbackReviewArm(t.Context(), item, &options, "", false, output); err != nil {
			t.Fatal(err)
		}
		if output.Budget != feedbackReviewBudget || len(output.Searches) != feedbackReviewBudget || len(output.Score.MissingRequired) != 0 {
			t.Fatalf("%s search budget or recall mismatch: %+v", output.Arm, output.Score)
		}
	}
	if fixed.Calls != 0 || model.Calls != len(queries) || len(requests) != len(queries) || model.Score.SearchMisses != 1 {
		t.Fatalf("fixed calls %d, Agent calls %d, misses %d", fixed.Calls, model.Calls, model.Score.SearchMisses)
	}
	close(requests)
	for messages := range requests {
		if !strings.Contains(messages, "问答复核审计 QA-7006") {
			t.Fatal("planner request did not include the shared audit result")
		}
		for _, forbidden := range []string{"required_evidence", item.Category, item.Expected.Disposition, "南港一线纳入试点。"} {
			if strings.Contains(messages, forbidden) {
				t.Fatalf("planner request included withheld field or content %q", forbidden)
			}
		}
	}
}
