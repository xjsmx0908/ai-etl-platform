package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/indexmanifest"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/userstore"
	"github.com/google/uuid"
)

func TestVerifyFeedbackQuotes(t *testing.T) {
	sources := map[string]feedbackSource{
		"one":   {SourceContext: query.SourceContext{DocID: "policy", Content: "The limit is ten days. Apply online."}, Version: "v2", Generation: "g2"},
		"two":   {SourceContext: query.SourceContext{DocID: "form", Content: "Use form A for corrections."}, Version: "v1", Generation: "g7"},
		"three": {SourceContext: query.SourceContext{DocID: "sensitive", Content: "示例密码：fake1234"}, Version: "v3", Generation: "g8"},
		"four":  {SourceContext: query.SourceContext{DocID: "manual", Content: "禁止按重置键。请先断电。"}, Version: "v1", Generation: "g1"},
		"five":  {SourceContext: query.SourceContext{DocID: "manual", Content: "禁止\n按重置键。请先断电。"}, Version: "v1", Generation: "g1"},
	}
	for _, test := range []struct {
		name, decision, want string
	}{
		{"complete sentences", `{"citations":[{"evidence_id":"one","quote":"The limit is ten days."},{"evidence_id":"two","quote":"Use form A for corrections."}]}`, "The limit is ten days.\n\nUse form A for corrections."},
		{"fragment omits negation", `{"citations":[{"evidence_id":"four","quote":"按重置键。"}]}`, ""},
		{"soft line break omits negation", `{"citations":[{"evidence_id":"five","quote":"按重置键。"}]}`, ""},
		{"unfinished fragment", `{"citations":[{"evidence_id":"two","quote":"Use form A"}]}`, ""},
		{"empty citations", `{"citations":[]}`, ""},
		{"blank quote", `{"citations":[{"evidence_id":"one","quote":" "}]}`, ""},
		{"foreign evidence identifier", `{"citations":[{"evidence_id":"elsewhere","quote":"The limit is ten days."}]}`, ""},
		{"mismatched source", `{"citations":[{"evidence_id":"two","quote":"The limit is ten days."}]}`, ""},
		{"paraphrase", `{"citations":[{"evidence_id":"one","quote":"The limit is 10 days."}]}`, ""},
		{"sensitive excerpt", `{"citations":[{"evidence_id":"three","quote":"示例密码：fake1234"}]}`, ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			var decision feedbackDecision
			if err := json.Unmarshal([]byte(test.decision), &decision); err != nil {
				t.Fatal(err)
			}
			correction := verifyFeedbackQuotes("How do I apply?", decision, sources)
			if test.want == "" {
				if correction != nil {
					t.Fatalf("accepted quote: %+v", correction)
				}
				return
			}
			if correction == nil || correction.Answer != test.want || len(correction.Citations) != 2 {
				t.Fatalf("correction = %+v, want %q with two citations", correction, test.want)
			}
			citation := correction.Citations[0]
			if citation.DocID != "policy" || citation.Version != "v2" || citation.Generation != "g2" ||
				citation.Content != "The limit is ten days." {
				t.Fatalf("incorrectly bound citation: %+v", citation)
			}
			if correction.Citations[1].Content != "Use form A for corrections." || sources["one"].Content != "The limit is ten days. Apply online." {
				t.Fatalf("source text was mutated or excerpt not preserved: %+v", correction.Citations)
			}
		})
	}
}

type feedbackHTTPStore struct {
	feedbackStore
	item        knowledgerepair.Feedback
	submissions int
}

func (store *feedbackHTTPStore) SaveSnapshot(_ context.Context, snapshot knowledgerepair.AnswerSnapshot) error {
	store.item.Snapshot = snapshot
	return nil
}

func TestFeedbackSnapshotSeparatesCitationsFromRetrievedSources(t *testing.T) {
	store := &feedbackHTTPStore{}
	service := &answerFeedbackAPI{store: store}
	cited := query.SourceContext{DocID: "manual-a", ChunkID: "a-1", DocumentVersionID: "v1", GenerationID: "g1", Content: "cited excerpt"}
	candidate := query.SourceContext{DocID: "manual-b", ChunkID: "b-1", DocumentVersionID: "v2", GenerationID: "g2", Content: "uncited excerpt"}
	response := query.Response{Answer: "Apply online.", Citations: []query.SourceContext{cited}, RetrievedSources: []query.SourceContext{candidate, cited}}
	if id := service.saveSnapshot(context.Background(), query.AccessContext{TenantID: "acme", UserID: "owner", Role: "user"},
		query.Request{Question: "How do I apply?"}, response, "manuals"); id == "" {
		t.Fatal("missing feedback snapshot")
	}
	var original feedbackOriginal
	if err := json.Unmarshal(store.item.Snapshot.Answer, &original); err != nil {
		t.Fatal(err)
	}
	want := knowledgerepair.FeedbackCitationIdentity{DocID: "manual-a", ChunkID: "a-1", DocumentVersionID: "v1", GenerationID: "g1"}
	if len(original.Citations) != 1 || original.Citations[0] != want {
		t.Fatalf("original citations = %+v, want %+v", original.Citations, want)
	}
	var retrieved []feedbackSource
	if err := json.Unmarshal(store.item.Snapshot.Citations, &retrieved); err != nil {
		t.Fatal(err)
	}
	if len(retrieved) != 2 || retrieved[0].DocID != "manual-b" || retrieved[0].Content != "" || retrieved[1].Content != "" {
		t.Fatalf("retrieved candidates = %+v", retrieved)
	}
}

func (store *feedbackHTTPStore) GetSnapshot(_ context.Context, tenant, subject, id string) (knowledgerepair.AnswerSnapshot, error) {
	snapshot := store.item.Snapshot
	if tenant != snapshot.TenantID || subject != snapshot.Subject || id != snapshot.ID {
		return knowledgerepair.AnswerSnapshot{}, knowledgerepair.ErrNotFound
	}
	return snapshot, nil
}

func (store *feedbackHTTPStore) Get(ctx context.Context, tenant, subject, id string) (knowledgerepair.Feedback, error) {
	_, err := store.GetSnapshot(ctx, tenant, subject, id)
	return store.item, err
}

func (store *feedbackHTTPStore) Create(ctx context.Context, tenant, subject, id, note string) (knowledgerepair.Feedback, error) {
	store.submissions++
	_, err := store.GetSnapshot(ctx, tenant, subject, id)
	store.item.Status = knowledgerepair.FeedbackPending
	store.item.Comment = note
	return store.item, err
}

type feedbackHTTPQueries struct {
	feedbackQueries
	spaceErr error
}

func (queries feedbackHTTPQueries) ResolveKnowledgeSpace(_ context.Context, space string, access query.AccessContext, capability knowledgecatalog.Capability) (knowledgecatalog.Space, error) {
	if space != "manuals" || access.UserID == "" || access.TenantID != "acme" || capability != knowledgecatalog.CapabilityQuery {
		return knowledgecatalog.Space{}, knowledgecatalog.ErrForbidden
	}
	return knowledgecatalog.Space{ID: space}, queries.spaceErr
}

type feedbackVisibility func(indexmanifest.GenerationReference) bool

func (resolve feedbackVisibility) ResolveVisibility(_ context.Context, tenant string, refs []indexmanifest.GenerationReference) ([]bool, error) {
	if tenant != "acme" {
		return nil, errors.New("unexpected tenant")
	}
	visible := make([]bool, len(refs))
	for index, ref := range refs {
		visible[index] = resolve(ref)
	}
	return visible, nil
}

type feedbackFollowUpQueries struct {
	feedbackHTTPQueries
	testing  *testing.T
	result   string
	onSearch func()
}

func (queries feedbackFollowUpQueries) FeedbackEvidence(_ context.Context, request query.Request, _ query.AccessContext) (query.Response, error) {
	if request.ApplicableScope != "factory" {
		queries.testing.Errorf("search lost the original scope: %+v", request)
	}
	if queries.onSearch != nil {
		queries.onSearch()
	}
	if request.Question == "How do I reset PUMP-47001?" {
		return query.Response{}, nil
	}
	return query.Response{RetrievedSources: []query.SourceContext{{
		DocID: "manual", ChunkID: "chunk", DocumentVersionID: "v2", GenerationID: "g2", Content: queries.result,
	}}}, nil
}

func TestFeedbackFollowUpPreservesOriginalIdentifier(t *testing.T) {
	const right = "Reset PUMP-47001 using button B."
	const wrong = "Reset PUMP-47002 using button A."
	for _, test := range []struct {
		name, source, quote, status string
		disableDuringSearch         bool
	}{
		{"different model in search result", wrong, wrong, "needs_review", false},
		{"different model in cited excerpt", right + " " + wrong, wrong, "needs_review", false},
		{"original model in cited excerpt", right, right, "corrected", false},
		{"user disabled during search", right, right, "needs_review", true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			users := newFakeUserStore()
			user := userstore.User{TenantID: "acme", Username: "owner", Role: "user", Active: true}
			if err := users.Create(ctx, &user); err != nil {
				t.Fatal(err)
			}
			docs := newFakeDocStore()
			if err := docs.Upsert(ctx, docstore.Document{
				TenantID: user.TenantID, DocID: "manual", KnowledgeSpaceID: "manuals", Permission: "internal",
				PublicationStatus: "published", DocStatus: "active", DeletionStatus: "active",
			}); err != nil {
				t.Fatal(err)
			}
			agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if test.disableDuringSearch {
					t.Error("agent received the question after query access was revoked")
				}
				var input struct {
					Evidence          []feedbackEvidence `json:"evidence"`
					RemainingSearches int                `json:"remaining_searches"`
				}
				if err := json.NewDecoder(r.Body).Decode(&input); err != nil {
					t.Error(err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if input.RemainingSearches > 0 {
					_ = json.NewEncoder(w).Encode(feedbackDecision{Disposition: "needs_review", FollowUpQuery: "pump reset procedure"})
					return
				}
				var decision feedbackDecision
				decision.Disposition = "corrects"
				for _, evidence := range input.Evidence {
					decision.Citations = append(decision.Citations, struct {
						ID    string `json:"evidence_id"`
						Quote string `json:"quote"`
					}{ID: evidence.ID, Quote: test.quote})
				}
				_ = json.NewEncoder(w).Encode(decision)
			}))
			defer agent.Close()
			queries := feedbackFollowUpQueries{testing: t, result: test.source}
			if test.disableDuringSearch {
				queries.onSearch = func() {
					active := false
					if _, err := users.Update(ctx, user.ID, userstore.UserPatch{Active: &active}); err != nil {
						t.Fatal(err)
					}
				}
			}
			service := &answerFeedbackAPI{
				queries: queries,
				visibility: feedbackVisibility(func(ref indexmanifest.GenerationReference) bool {
					return ref.DocumentID == "manual" && ref.DocumentVersionID == "v2" && ref.GenerationID == "g2"
				}),
				repairs: &knowledgeRepairAPI{
					users: users, docs: docs, agentURL: agent.URL, client: agent.Client(),
				},
			}
			result, repair, err := service.inspect(ctx, knowledgerepair.Feedback{Snapshot: knowledgerepair.AnswerSnapshot{
				TenantID: user.TenantID, Subject: user.ID, SpaceID: "manuals", Question: "How do I reset PUMP-47001?",
				Authorization: json.RawMessage(`{"role":"user","applicable_scope":"factory"}`),
				Answer:        json.RawMessage(`{"text":"No matching evidence", "refusal_reason":"exact_evidence_missing"}`),
				Citations:     json.RawMessage(`[]`),
			}})
			if err != nil || result.Status != test.status {
				t.Fatalf("status=%s, want %s, error=%v", result.Status, test.status, err)
			}
			if test.status == "corrected" {
				if repair != nil || result.Correction == nil || result.Correction.Answer != right {
					t.Fatalf("expected the original model's correction, got %+v (repair=%+v)", result, repair)
				}
			} else if (repair == nil) != test.disableDuringSearch || result.Correction != nil {
				t.Fatalf("expected manual review without a correction, got %+v (repair=%+v)", result, repair)
			}
		})
	}
}

func TestDiagnoseFeedbackAcceptsLargeValidRequest(t *testing.T) {
	const minimumSize = 64 << 10
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || len(body) <= minimumSize || len(body) > feedbackBodyLimit {
			t.Errorf("request length=%d error=%v", len(body), err)
		}
		_ = json.NewEncoder(w).Encode(feedbackDecision{Disposition: "confirms"})
	}))
	defer agent.Close()
	service := answerFeedbackAPI{repairs: &knowledgeRepairAPI{agentURL: agent.URL, client: agent.Client()}}
	item := knowledgerepair.Feedback{
		Snapshot: knowledgerepair.AnswerSnapshot{Question: strings.Repeat("设备", 1000)},
		Comment:  strings.Repeat("请复核", 300),
	}
	evidence := make([]feedbackEvidence, 10)
	for index := range evidence {
		evidence[index] = feedbackEvidence{ID: uuid.NewString(), Text: strings.Repeat("设备", 1250)}
	}
	decision, err := service.diagnoseFeedback(context.Background(), item, feedbackOriginal{Text: "旧回答"}, evidence, 0)
	if err != nil || decision.Disposition != "confirms" {
		t.Fatalf("diagnosis=%+v error=%v", decision, err)
	}
}

type feedbackJobStore struct {
	feedbackStore
	job        knowledgerepair.Feedback
	retryCount int
	status     knowledgerepair.FeedbackStatus
	repair     *knowledgerepair.Case
}

func (store *feedbackJobStore) Claim(context.Context, time.Duration, int) (knowledgerepair.Feedback, error) {
	return store.job, nil
}

func (store *feedbackJobStore) Retry(context.Context, knowledgerepair.Feedback, int) error {
	store.retryCount++
	return nil
}

func (store *feedbackJobStore) Complete(_ context.Context, _ knowledgerepair.Feedback, status knowledgerepair.FeedbackStatus, _ json.RawMessage, repair *knowledgerepair.Case) error {
	store.status = status
	store.repair = repair
	return nil
}

func TestFeedbackWorkerRetriesAgentFailureUntilExhausted(t *testing.T) {
	ctx := context.Background()
	users := newFakeUserStore()
	user := userstore.User{TenantID: "acme", Username: "owner", Role: "user", Active: true}
	if err := users.Create(ctx, &user); err != nil {
		t.Fatal(err)
	}
	agent := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusServiceUnavailable)
	}))
	defer agent.Close()
	store := &feedbackJobStore{job: knowledgerepair.Feedback{Snapshot: knowledgerepair.AnswerSnapshot{
		ID: uuid.NewString(), TenantID: user.TenantID, Subject: user.ID, SpaceID: "manuals",
		Question: "How do I reset PUMP-47001?", Authorization: json.RawMessage(`{"role":"user","applicable_scope":"factory"}`),
		Answer: json.RawMessage(`{"text":"No matching evidence"}`), Citations: json.RawMessage(`[]`),
	}}}
	service := answerFeedbackAPI{store: store, queries: feedbackFollowUpQueries{testing: t},
		repairs: &knowledgeRepairAPI{users: users, agentURL: agent.URL, client: agent.Client()},
	}

	store.job.Attempts = feedbackAttempts - 1
	if !service.runNext(ctx) || store.retryCount != 1 || store.status != "" {
		t.Fatalf("transient failure: retries=%d status=%q", store.retryCount, store.status)
	}
	store.job.Attempts = feedbackAttempts
	if !service.runNext(ctx) || store.retryCount != 1 || store.status != knowledgerepair.FeedbackFailed {
		t.Fatalf("exhausted attempts: retries=%d status=%q", store.retryCount, store.status)
	}
	if store.repair == nil || store.repair.Status != "diagnosis_failed" {
		t.Fatalf("exhausted attempt did not create a failed diagnosis for review: %+v", store.repair)
	}
}

func TestFeedbackWorkerRecoversExhaustedLeaseWithoutAgent(t *testing.T) {
	ctx := context.Background()
	users := newFakeUserStore()
	user := userstore.User{TenantID: "acme", Username: "owner", Role: "user", Active: true}
	if err := users.Create(ctx, &user); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, space string
		accessErr   error
		status      knowledgerepair.FeedbackStatus
		handoff     bool
	}{
		{name: "managed", space: "manuals", status: knowledgerepair.FeedbackFailed, handoff: true},
		{name: "personal", space: "user-uploads", status: knowledgerepair.FeedbackFailed},
		{name: "revoked", space: "manuals", accessErr: knowledgecatalog.ErrForbidden, status: knowledgerepair.FeedbackFailed},
		{name: "access unavailable", space: "manuals", accessErr: errors.New("database temporarily unavailable")},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &feedbackJobStore{job: knowledgerepair.Feedback{
				Snapshot: knowledgerepair.AnswerSnapshot{
					ID: uuid.NewString(), TenantID: user.TenantID, Subject: user.ID, SpaceID: test.space,
					Question: "What is the limit?", Authorization: json.RawMessage(`{"role":"user"}`),
				},
				Comment: "Confirm the limit for model A", Attempts: feedbackAttempts, RecoveryOnly: true,
			}}
			service := answerFeedbackAPI{
				store: store, queries: feedbackHTTPQueries{spaceErr: test.accessErr},
				repairs: &knowledgeRepairAPI{users: users},
			}
			if !service.runNext(ctx) || store.retryCount != 0 || store.status != test.status || (store.repair != nil) != test.handoff {
				t.Fatalf("recovery: retries=%d status=%q repair=%+v", store.retryCount, store.status, store.repair)
			}
			if store.repair != nil && (store.repair.Status != "diagnosis_failed" || store.repair.FeedbackOrigin.Issue != store.job.Comment) {
				t.Fatalf("incorrect work order: %+v", store.repair)
			}
		})
	}
}

func TestAnswerFeedbackHTTPAccess(t *testing.T) {
	const quote = "Use form A for corrections."
	for _, test := range []struct {
		name, method              string
		currentRole, originalRole string
		documentSpace, generation string
		resultStatus              string
		tenant, subject           string
		noQuery, inactive         bool
		unauthenticated           bool
		unhealthy, staleOriginal  bool
		spaceErr                  error
		code                      int
		status                    string
		submissions               int
	}{
		{name: "authenticated owner", method: http.MethodPost, code: http.StatusAccepted, status: "queued", submissions: 1},
		{name: "authentication required", method: http.MethodPost, unauthenticated: true, code: http.StatusUnauthorized},
		{name: "query scope required", method: http.MethodPost, noQuery: true, code: http.StatusForbidden},
		{name: "other tenant", method: http.MethodPost, tenant: "another", code: http.StatusNotFound},
		{name: "other answer owner", method: http.MethodPost, subject: "another", code: http.StatusNotFound},
		{name: "wrong owner reading", method: http.MethodGet, subject: "another", code: http.StatusNotFound},
		{name: "workspace membership revoked", method: http.MethodPost, spaceErr: knowledgecatalog.ErrForbidden, code: http.StatusForbidden},
		{name: "account disabled", method: http.MethodGet, inactive: true, code: http.StatusForbidden},
		{name: "authorized published correction", method: http.MethodGet, code: http.StatusOK, status: "corrected"},
		{name: "source blocked after demotion", method: http.MethodGet, currentRole: "readonly", code: http.StatusOK, status: "needs_review"},
		{name: "source blocked at original role", method: http.MethodGet, currentRole: "admin", originalRole: "readonly", code: http.StatusOK, status: "needs_review"},
		{name: "source moved across workspace", method: http.MethodGet, documentSpace: "different", code: http.StatusOK, status: "needs_review"},
		{name: "source generation replaced", method: http.MethodGet, generation: "newer", code: http.StatusOK, status: "needs_review"},
		{name: "published generation no longer healthy", method: http.MethodGet, unhealthy: true, code: http.StatusOK, status: "needs_review"},
		{name: "confirmation with current evidence", method: http.MethodGet, resultStatus: "confirmed", code: http.StatusOK, status: "confirmed"},
		{name: "confirmation withdrew after original evidence was replaced", method: http.MethodGet, resultStatus: "confirmed", staleOriginal: true, code: http.StatusOK, status: "needs_review"},
	} {
		t.Run(test.name, func(t *testing.T) {
			currentRole, originalRole := test.currentRole, test.originalRole
			if currentRole == "" {
				currentRole = "user"
			}
			if originalRole == "" {
				originalRole = "user"
			}
			users := newFakeUserStore()
			user := userstore.User{TenantID: "acme", Username: "owner", Role: currentRole, Active: !test.inactive}
			if err := users.Create(context.Background(), &user); err != nil {
				t.Fatal(err)
			}
			scope, _ := json.Marshal(feedbackAccess{Role: originalRole})
			submittedAt := time.Now().UTC().Truncate(time.Second)
			snapshot := knowledgerepair.AnswerSnapshot{
				ID: uuid.NewString(), TenantID: user.TenantID, Subject: user.ID, SpaceID: "manuals", Authorization: scope,
				Question: "Which procedure applies?", ExpiresAt: submittedAt.Add(time.Hour),
			}
			originalGeneration := "g2"
			if test.staleOriginal {
				originalGeneration = "retired"
			}
			snapshot.Citations, _ = json.Marshal([]feedbackSource{{
				SourceContext: query.SourceContext{DocID: "policy"}, Version: "v2", Generation: originalGeneration,
			}})
			resultStatus := test.resultStatus
			if resultStatus == "" {
				resultStatus = "corrected"
			}
			result, _ := json.Marshal(feedbackResult{Status: resultStatus, Correction: &feedbackCorrection{
				Answer: quote, Citations: []feedbackSource{{
					SourceContext: query.SourceContext{DocID: "policy", Content: quote}, Version: "v2", Generation: "g2",
				}},
			}})
			store := &feedbackHTTPStore{item: knowledgerepair.Feedback{
				Snapshot: snapshot, Status: knowledgerepair.FeedbackCompleted, Result: result, CreatedAt: submittedAt,
			}}
			documentSpace, generation := test.documentSpace, test.generation
			if documentSpace == "" {
				documentSpace = snapshot.SpaceID
			}
			if generation == "" {
				generation = "g2"
			}
			docs := newFakeDocStore()
			if err := docs.Upsert(context.Background(), docstore.Document{
				TenantID: snapshot.TenantID, DocID: "policy", KnowledgeSpaceID: documentSpace,
				Permission: "internal", PublicationStatus: "published", DocStatus: "active", DeletionStatus: "active",
			}); err != nil {
				t.Fatal(err)
			}
			service := &answerFeedbackAPI{store: store, queries: feedbackHTTPQueries{spaceErr: test.spaceErr},
				repairs: &knowledgeRepairAPI{users: users, docs: docs},
				visibility: feedbackVisibility(func(ref indexmanifest.GenerationReference) bool {
					return !test.unhealthy && ref.DocumentID == "policy" && ref.DocumentVersionID == "v2" && ref.GenerationID == generation
				}),
			}

			principal := auth.Principal{TenantID: user.TenantID, SubjectID: user.ID, Role: user.Role, Capabilities: []string{auth.ScopeQuery}}
			if test.tenant != "" {
				principal.TenantID = test.tenant
			}
			if test.subject != "" {
				principal.SubjectID = test.subject
			}
			if test.noQuery {
				principal.Capabilities = []string{auth.ScopeUpload}
			}
			authenticator := httpAuthenticatorStub{principal: principal}
			if test.unauthenticated {
				authenticator.err = errors.New("invalid credential")
			}
			mux := http.NewServeMux()
			mux.Handle("/v1/qa-feedback/{answerID}", requireScopes(auth.ScopeQuery)(http.HandlerFunc(service.handleFeedback)))
			req := httptest.NewRequest(test.method, "/v1/qa-feedback/"+snapshot.ID, strings.NewReader(`{"note":"  Check the model.  "}`))
			req.Header.Set("Content-Type", "application/json")
			recorder := httptest.NewRecorder()
			auth.Middleware(authenticator)(mux).ServeHTTP(recorder, req)
			if recorder.Code != test.code || store.submissions != test.submissions {
				t.Fatalf("code=%d want=%d submissions=%d want=%d body=%s",
					recorder.Code, test.code, store.submissions, test.submissions, recorder.Body.String())
			}
			if test.submissions == 1 && store.item.Comment != "Check the model." {
				t.Fatalf("stored note=%q", store.item.Comment)
			}
			if test.status != "" {
				var output feedbackDetails
				if err := json.Unmarshal(recorder.Body.Bytes(), &output); err != nil || output.Status != test.status {
					t.Fatalf("body=%s want status=%s error=%v", recorder.Body.String(), test.status, err)
				}
				if output.Question != snapshot.Question || !output.SubmittedAt.Equal(submittedAt) ||
					output.ExpiresAt == nil || !output.ExpiresAt.Equal(snapshot.ExpiresAt) {
					t.Fatalf("missing authorized tracking details: %+v", output)
				}
				showCorrection := test.status == "corrected" || test.status == "confirmed"
				if showCorrection && (output.Correction == nil || output.Correction.Answer != quote) {
					t.Fatalf("missing correction: %+v", output)
				}
				if !showCorrection && output.Correction != nil {
					t.Fatalf("unexpected correction: %+v", output)
				}
			}
		})
	}
}
