package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"ai-etl-pipeline/internal/agent"
	"ai-etl-pipeline/internal/agentapi"
)

func TestReplayArmsUseSameDiagnosisRequest(testingT *testing.T) {
	incidentCase := testReplayIncident()
	diagnosisReply := `{"type":"final","final":{"disposition":"stale_projection","reason":"The answer used the older generation.","evidence":["EVIDENCE-QA900-01","EVIDENCE-QA900-02","EVIDENCE-QA900-03"]}}`
	indexReply := `{"type":"tool_call","tool_name":"lookup","arguments":{"source":"index","key":"INDEX-QA900"}}`
	releaseReply := `{"type":"tool_call","tool_name":"lookup","arguments":{"source":"release","key":"RELEASE-QA900"}}`
	responses := make(chan string, 5)
	for _, response := range []string{diagnosisReply, indexReply, releaseReply, indexReply, diagnosisReply} {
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

	options := agentapi.LLMPlannerOptions{Endpoint: server.URL, Model: "test-model", Tools: []agent.ToolDefinition{lookupTool}}
	for _, trial := range []struct {
		arm   string
		calls int
	}{{"fixed", 1}, {"agent", 4}} {
		state := newReplay(&incidentCase)
		output := result{Arm: trial.arm}
		if err := runArm(testingT.Context(), &incidentCase, state, &options, "", &output); err != nil {
			testingT.Fatalf("%s replay failed: %v", trial.arm, err)
		}
		if output.ModelCalls != trial.calls || !scoreDiagnosis(&incidentCase, state.observed, output.Diagnosis).Pass {
			testingT.Fatalf("%s replay returned %d model calls and diagnosis %+v, want %d calls and a passing diagnosis", trial.arm, output.ModelCalls, output.Diagnosis, trial.calls)
		}
	}
	if len(requests) != cap(responses) {
		testingT.Fatalf("received %d model requests, want %d", len(requests), cap(responses))
	}
	fixedDiagnosis := <-requests
	for _, expected := range []reference{{Source: "release", Key: "RELEASE-QA900"}, {Source: "release", Key: "RELEASE-QA900"}, {Source: "index", Key: "INDEX-QA900"}} {
		request := <-requests
		if !strings.Contains(string(request["tools"]), `"name":"lookup"`) {
			testingT.Fatalf("lookup request did not declare the lookup tool: %s", request["tools"])
		}
		messages := requestMessages(testingT, request)
		_, snapshotJSON, _ := strings.Cut(messages[1]["content"], ": ")
		var snapshot struct {
			Task string `json:"task"`
		}
		if err := json.Unmarshal([]byte(snapshotJSON), &snapshot); err != nil {
			testingT.Fatal(err)
		}
		var input replayInput
		if err := json.Unmarshal([]byte(snapshot.Task), &input); err != nil {
			testingT.Fatal(err)
		}
		if len(input.Available) != 1 || input.Available[0] != expected {
			testingT.Fatalf("available lookups = %+v, want %+v", input.Available, expected)
		}
	}
	agentDiagnosis := <-requests
	if !reflect.DeepEqual(fixedDiagnosis, agentDiagnosis) {
		testingT.Fatalf("fixed and Agent diagnosis requests differ: %s vs %s", fixedDiagnosis["messages"], agentDiagnosis["messages"])
	}
	if fixedDiagnosis["tools"] != nil || requestMessages(testingT, fixedDiagnosis)[0]["content"] != diagnosisPrompt {
		testingT.Fatal("diagnosis request must use the diagnosis prompt without a tool schema")
	}
}

func requestMessages(testingT *testing.T, request map[string]json.RawMessage) []map[string]string {
	testingT.Helper()
	var messages []map[string]string
	if err := json.Unmarshal(request["messages"], &messages); err != nil {
		testingT.Fatal(err)
	}
	if len(messages) != 2 || messages[0]["role"] != "system" || messages[1]["role"] != "user" {
		testingT.Fatalf("expected system and user messages, got %+v", messages)
	}
	return messages
}
