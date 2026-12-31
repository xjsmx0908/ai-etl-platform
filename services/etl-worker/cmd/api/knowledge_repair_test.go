package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/publicationworkflow"
	"ai-etl-pipeline/internal/query"
)

func TestRepairProbeCitesExactRelease(t *testing.T) {
	candidate := publicationworkflow.Candidate{DocumentID: "policy", DocumentVersionID: "v2", GenerationID: "g2"}
	exact := knowledgerepair.Citation{DocID: "policy", DocumentVersionID: "v2", GenerationID: "g2"}
	stale := knowledgerepair.Citation{DocID: "policy", DocumentVersionID: "v2", GenerationID: "g1"}
	for _, test := range []struct {
		name      string
		answer    string
		refusal   string
		citations []knowledgerepair.Citation
		want      bool
	}{
		{name: "exact", answer: "Limit is 30.", citations: []knowledgerepair.Citation{exact}, want: true},
		{name: "stale generation", answer: "Limit is 30.", citations: []knowledgerepair.Citation{stale}},
		{name: "mixed generations", answer: "Limit is 30.", citations: []knowledgerepair.Citation{exact, stale}},
		{name: "same ID without version", answer: "Limit is 30.", citations: []knowledgerepair.Citation{{DocID: "policy"}}},
		{name: "other document", answer: "Limit is 30.", citations: []knowledgerepair.Citation{{DocID: "other"}}},
		{name: "refusal", answer: "Cannot answer.", refusal: "insufficient_evidence", citations: []knowledgerepair.Citation{exact}},
		{name: "blank answer", citations: []knowledgerepair.Citation{exact}},
	} {
		t.Run(test.name, func(t *testing.T) {
			probe := knowledgerepair.Probe{Answer: test.answer, RefusalReason: test.refusal, Citations: test.citations}
			if got := repairProbeCitesExactRelease(probe, candidate); got != test.want {
				t.Fatalf("exact citation check = %t, want %t", got, test.want)
			}
		})
	}
}

func TestRepairDiagnosisRejectsEvidenceOutsideRun(t *testing.T) {
	evidence := []knowledgerepair.Evidence{{ID: "search-1", Name: "search"}, {ID: "probe-1", Name: "probe"}}
	diagnosis := knowledgerepair.Diagnosis{
		Disposition: "awaiting_publication", Summary: "A candidate exists.", Recommendation: "Review the candidate.",
		EvidenceIDs: []string{"search-1"},
		ToolCalls:   []knowledgerepair.ToolCall{{Name: "search", EvidenceID: "search-1"}, {Name: "probe", EvidenceID: "probe-1"}},
	}
	if !repairDiagnosisValid(diagnosis, evidence) {
		t.Fatal("rejected diagnosis backed by recorded evidence")
	}
	diagnosis.EvidenceIDs = []string{"search-1", "another-run"}
	if repairDiagnosisValid(diagnosis, evidence) {
		t.Fatal("accepted a citation outside this run")
	}
	diagnosis.EvidenceIDs = []string{"search-1", "search-1"}
	if repairDiagnosisValid(diagnosis, evidence) {
		t.Fatal("accepted duplicate evidence IDs")
	}
	diagnosis.EvidenceIDs = []string{"probe-1"}
	diagnosis.ToolCalls[0].Name = "document"
	if repairDiagnosisValid(diagnosis, evidence) {
		t.Fatal("accepted a tampered tool transcript")
	}
}

type repairTestQuery struct {
	t     *testing.T
	calls int
}

func (q *repairTestQuery) Ask(_ context.Context, request query.Request, access query.AccessContext) (query.Response, error) {
	q.t.Helper()
	q.calls++
	if request.KnowledgeSpaceID != "managed" || request.Question != "Original question?" || request.ApplicableScope != "factory" ||
		access != (query.AccessContext{TenantID: "tenant-a", UserID: "admin-1", Role: "admin"}) {
		q.t.Fatalf("unexpected probe request %+v and access %+v", request, access)
	}
	return query.Response{Answer: "No match."}, nil
}

func TestRepairToolUsesOnlyBoundProbeAndRejectsExpiredToken(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	token := strings.Repeat("k", 72)
	queryService := &repairTestQuery{t: t}
	service := &knowledgeRepairAPI{queries: queryService, runs: map[string]*repairRun{
		token: {ctx: ctx, actor: auth.Principal{TenantID: "tenant-a", SubjectID: "admin-1", Role: "admin"},
			spaceID: "managed", question: "Original question?", applicableScope: "factory"},
	}}
	call := func(credential, body string, want int) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/internal/knowledge-repair/tool", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+credential)
		recorder := httptest.NewRecorder()
		service.handleTool(recorder, request)
		if recorder.Code != want {
			t.Fatalf("tool returned %d, want %d, body %s", recorder.Code, want, recorder.Body.String())
		}
	}
	call(strings.Repeat("m", 72), `{"name":"probe"}`, http.StatusUnauthorized)
	call(token, `{"name":"probe","query":"Injected question"}`, http.StatusBadRequest)
	call(token, `{"name":"probe"}`, http.StatusOK)
	call(token, `{"name":"probe"}`, http.StatusTooManyRequests)
	cancel()
	call(token, `{"name":"probe"}`, http.StatusUnauthorized)
	if queryService.calls != 1 {
		t.Fatalf("ran %d probes, want 1", queryService.calls)
	}
}
