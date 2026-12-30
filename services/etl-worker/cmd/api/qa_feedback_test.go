package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/publicationworkflow"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/userstore"
	"github.com/google/uuid"
)

func TestVerifyFeedbackQuotes(t *testing.T) {
	sources := map[string]feedbackSource{
		"one":   {SourceContext: query.SourceContext{DocID: "policy", Content: "The limit is ten days. Apply online."}, Version: "v2", Generation: "g2"},
		"two":   {SourceContext: query.SourceContext{DocID: "form", Content: "Use form A for corrections."}, Version: "v1", Generation: "g7"},
		"three": {SourceContext: query.SourceContext{DocID: "sensitive", Content: "示例密码：fake1234"}, Version: "v3", Generation: "g8"},
	}
	for _, test := range []struct {
		name, decision, want string
	}{
		{"exact slices", `{"citations":[{"evidence_id":"one","quote":"The limit is ten days."},{"evidence_id":"two","quote":"Use form A"}]}`, "The limit is ten days.\n\nUse form A"},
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
			correction := verifyFeedbackQuotes(decision, sources)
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
			if correction.Citations[1].Content != "Use form A" || sources["one"].Content != "The limit is ten days. Apply online." {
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

type feedbackHTTPReleases struct{ stubReleasePairs }

func (feedbackHTTPReleases) CurrentCandidate(context.Context, string, string) (publicationworkflow.Candidate, bool, error) {
	return publicationworkflow.Candidate{}, false, nil
}

func TestAnswerFeedbackHTTPAccess(t *testing.T) {
	const quote = "Use form A for corrections."
	for _, test := range []struct {
		name, method              string
		currentRole, originalRole string
		documentSpace, generation string
		tenant, subject           string
		noQuery, inactive         bool
		unauthenticated           bool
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
			snapshot := knowledgerepair.AnswerSnapshot{
				ID: uuid.NewString(), TenantID: user.TenantID, Subject: user.ID, SpaceID: "manuals", Authorization: scope,
			}
			result, _ := json.Marshal(feedbackResult{Status: "corrected", Correction: &feedbackCorrection{
				Answer: quote, Citations: []feedbackSource{{
					SourceContext: query.SourceContext{DocID: "policy", Content: quote}, Version: "v2", Generation: "g2",
				}},
			}})
			store := &feedbackHTTPStore{item: knowledgerepair.Feedback{
				Snapshot: snapshot, Status: knowledgerepair.FeedbackCompleted, Result: result,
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
			releases := feedbackHTTPReleases{stubReleasePairs{found: true, pair: publicationworkflow.ReleasePair{
				PublishedVersionID: "v2", PublishedGenerationID: generation,
			}}}
			service := &answerFeedbackAPI{store: store, queries: feedbackHTTPQueries{spaceErr: test.spaceErr},
				repairs: &knowledgeRepairAPI{users: users, docs: docs, releases: releases},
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
				var output feedbackResult
				if err := json.Unmarshal(recorder.Body.Bytes(), &output); err != nil || output.Status != test.status {
					t.Fatalf("body=%s want status=%s error=%v", recorder.Body.String(), test.status, err)
				}
				if test.status == "corrected" && (output.Correction == nil || output.Correction.Answer != quote) {
					t.Fatalf("missing correction: %+v", output)
				}
				if test.status != "corrected" && output.Correction != nil {
					t.Fatalf("unexpected correction: %+v", output)
				}
			}
		})
	}
}
