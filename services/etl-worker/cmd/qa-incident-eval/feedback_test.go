package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"testing"

	"ai-etl-pipeline/internal/agentapi"
)

func TestFeedbackSearchRespectsVisibilityAndBudget(testingT *testing.T) {
	item := feedbackCase{
		Scope: "north",
		Records: []feedbackRecord{
			{ID: "D-01", Source: "document", Title: "北仓轮班手册", Scope: "north"},
			{ID: "D-02", Source: "document", Title: "南仓轮班手册", Scope: "south"},
			{ID: "D-03", Source: "document", Title: "北仓工资表", Scope: "north", Restricted: true},
			{ID: "R-01", Source: "release", Title: "轮班发布记录"},
		},
	}
	state := feedbackReplay{item: &item}
	for _, query := range []string{"D-02", "D-03"} {
		if entry := state.search("any", query); entry != nil {
			testingT.Fatalf("search for %s returned inaccessible record %+v", query, entry)
		}
	}
	if entry := state.search("document", "北仓轮班"); entry == nil || entry.ID != "D-01" {
		testingT.Fatalf("Chinese title search returned %+v, want D-01", entry)
	}
	if entry := state.search("any", "D-01"); entry != nil {
		testingT.Fatalf("a previously seen record used another result slot: %+v", entry)
	}
	if entry := state.search("release", "R-01"); entry != nil {
		testingT.Fatalf("search after budget exhaustion returned %+v", entry)
	}
	if len(state.searches) != lookupBudget || len(state.observed) != 1 {
		testingT.Fatalf("got %d searches and %d observed records", len(state.searches), len(state.observed))
	}
}

func TestFixedFeedbackPilotFindsRequiredEvidence(testingT *testing.T) {
	cases, err := loadFeedback("../../../../scripts/fixtures/qa-feedback-pilot.json")
	if err != nil {
		testingT.Fatal(err)
	}
	for index := range cases {
		state := feedbackReplay{item: &cases[index]}
		state.fixed()
		var output feedbackResult
		finishFeedback(&state, &output)
		if !output.Score.EvidenceComplete {
			testingT.Errorf("%s: expected all necessary evidence, got %v", state.item.ID, output.Records)
		}
	}
}

func TestFeedbackBranchingCasesCanFollowAuditSnapshotKey(testingT *testing.T) {
	cases, err := loadFeedback("../../../../scripts/fixtures/qa-feedback-branching.json")
	if err != nil {
		testingT.Fatal(err)
	}
	ticketID := regexp.MustCompile(`复核单号 (ZD-[0-9]{4})`)
	snapshotKey := regexp.MustCompile(`规则快照标识为 ([A-Z]{3}-[0-9]{4})`)
	for _, trial := range []struct {
		id         string
		snapshotID string
	}{
		{id: "QFB01", snapshotID: "R-KF25"},
		{id: "QFB02", snapshotID: "R-WG69"},
	} {
		testingT.Run(trial.id, func(testingT *testing.T) {
			index := slices.IndexFunc(cases, func(item feedbackCase) bool {
				return item.ID == trial.id
			})
			if index < 0 {
				testingT.Fatalf("fixture is missing %s", trial.id)
			}
			baseline := feedbackReplay{item: &cases[index]}
			baseline.fixed()
			var fixedOutput feedbackResult
			finishFeedback(&baseline, &fixedOutput)
			if slices.Contains(fixedOutput.Records, trial.snapshotID) {
				testingT.Fatalf("baseline should miss snapshot %s, got %v", trial.snapshotID, fixedOutput.Records)
			}

			targeted := feedbackReplay{item: &cases[index]}
			ticket := ticketID.FindStringSubmatch(targeted.item.Report)
			if len(ticket) == 0 {
				testingT.Fatal("feedback is missing its ticket number")
			}
			audit := targeted.search("audit", ticket[1])
			if audit == nil || audit.ID != "A-RM12" {
				testingT.Fatalf("audit search returned %+v, want A-RM12", audit)
			}
			match := snapshotKey.FindStringSubmatch(audit.Text)
			if len(match) == 0 {
				testingT.Fatalf("audit record %s is missing its snapshot key", audit.ID)
			}
			snapshot := targeted.search("release", match[1])
			if snapshot == nil || snapshot.ID != trial.snapshotID {
				testingT.Fatalf("search for snapshot key %s returned %+v, want %s", match[1], snapshot, trial.snapshotID)
			}
			targeted.search("document", "退费 表单 审批")
			var targetedOutput feedbackResult
			finishFeedback(&targeted, &targetedOutput)
			if !targetedOutput.Score.EvidenceComplete || len(targetedOutput.Searches) != 3 {
				testingT.Fatalf("expected all necessary evidence in three searches, got %+v", targetedOutput.Searches)
			}
		})
	}
}

func TestFeedbackArmsUseSameDiagnosisRequest(testingT *testing.T) {
	item := feedbackCase{
		Report: "Was the printed shift schedule current?",
		AsOf:   "2026-09-09T15:40:00+08:00",
		Scope:  "north",
		Answer: "Use the printed shift schedule.",
		Records: []feedbackRecord{
			{ID: "D-01", Source: "document", Title: "Printed shift schedule", Text: "Applies at the north warehouse."},
			{ID: "R-01", Source: "release", Title: "Shift schedule release", Text: "The printed schedule applies through September 9."},
		},
		Expected: expected{Disposition: "correct_answer", RequiredEvidence: []string{"D-01", "R-01"}},
	}
	diagnosisReply := `{"type":"final","final":{"disposition":"correct_answer","reason":"The printed schedule still applied at the reported time.","evidence":["D-01","R-01"],"next_step":"Keep using the printed schedule for this shift."}}`
	responses := make(chan string, 5)
	for _, response := range []string{
		diagnosisReply,
		`{"type":"tool_call","tool_name":"search","arguments":{"source":"release","query":"shift schedule"}}`,
		`{"type":"tool_call","tool_name":"search","arguments":{"query":"printed shift schedule"}}`,
		`{"type":"final","final":{"stop":true}}`,
		diagnosisReply,
	} {
		responses <- response
	}
	close(responses)
	requests := make(chan map[string]json.RawMessage, cap(responses))
	server := httptest.NewServer(http.HandlerFunc(func(writer http.ResponseWriter, request *http.Request) {
		var body map[string]json.RawMessage
		if err := json.NewDecoder(request.Body).Decode(&body); err != nil {
			http.Error(writer, err.Error(), http.StatusBadRequest)
			return
		}
		response, ok := <-responses
		if !ok {
			http.Error(writer, "unexpected model call", http.StatusBadRequest)
			return
		}
		requests <- body
		writer.Header().Set("Content-Type", "application/json")
		_, _ = fmt.Fprintf(writer, `{"choices":[{"message":{"content":%q}}]}`, response)
	}))
	defer server.Close()

	options := agentapi.LLMPlannerOptions{Endpoint: server.URL, Model: "test-model"}
	for _, trial := range []struct {
		arm         string
		calls       int
		observedIDs []string
	}{
		{arm: "fixed", calls: 1, observedIDs: []string{"D-01", "R-01"}},
		{arm: "agent", calls: 4, observedIDs: []string{"R-01", "D-01"}},
	} {
		state := feedbackReplay{item: &item}
		output := feedbackResult{Arm: trial.arm}
		if err := runFeedbackArm(testingT.Context(), &state, &options, "", &output); err != nil {
			testingT.Fatalf("%s replay failed: %v", trial.arm, err)
		}
		finishFeedback(&state, &output)
		if output.Calls != trial.calls || !output.Score.Pass {
			testingT.Fatalf("%s replay returned %d calls and score %+v, want %d calls and a passing score", trial.arm, output.Calls, output.Score, trial.calls)
		}
		if !slices.Equal(output.Records, trial.observedIDs) {
			testingT.Fatalf("%s observed IDs = %v, want %v", trial.arm, output.Records, trial.observedIDs)
		}
	}
	if len(requests) != cap(responses) {
		testingT.Fatalf("received %d model requests, want %d", len(requests), cap(responses))
	}
	fixedDiagnosis := <-requests
	for range 3 {
		if request := <-requests; request["tools"] == nil {
			testingT.Fatal("planning request must declare the search tool")
		}
	}
	agentDiagnosis := <-requests
	if !reflect.DeepEqual(fixedDiagnosis, agentDiagnosis) {
		testingT.Fatalf("fixed and Agent diagnosis requests differ: %s vs %s", fixedDiagnosis["messages"], agentDiagnosis["messages"])
	}
	if fixedDiagnosis["tools"] != nil || requestMessages(testingT, fixedDiagnosis)[0]["content"] != feedbackDiagnosisPrompt {
		testingT.Fatal("diagnosis request must use the feedback diagnosis prompt without a tool schema")
	}
}

func TestFeedbackScoringRejectsUnobservedCitationsAndMissingNextStep(testingT *testing.T) {
	item := feedbackCase{
		Expected: expected{Disposition: "needs_human", RequiredEvidence: []string{"D-01"}},
	}
	state := feedbackReplay{item: &item, observed: []feedbackRecord{{ID: "D-01"}}}
	verdict := diagnosis{Disposition: "needs_human", Reason: "The line list requires approval.", Evidence: []string{"D-01"}}
	for _, trial := range []struct {
		name     string
		evidence []string
		nextStep string
	}{
		{name: "citation of unseen record", evidence: []string{"D-01", "D-02"}, nextStep: "Ask the reviewer."},
		{name: "blank next step", evidence: []string{"D-01"}, nextStep: " "},
	} {
		testingT.Run(trial.name, func(testingT *testing.T) {
			output := feedbackResult{Diagnosis: feedbackDiagnosis{diagnosis: verdict, NextStep: trial.nextStep}}
			output.Diagnosis.Evidence = trial.evidence
			finishFeedback(&state, &output)
			if !output.Score.DispositionCorrect || !output.Score.EvidenceComplete || output.Score.Pass {
				testingT.Fatalf("expected a correct disposition and complete evidence with a failing score, got %+v", output.Score)
			}
		})
	}
}
