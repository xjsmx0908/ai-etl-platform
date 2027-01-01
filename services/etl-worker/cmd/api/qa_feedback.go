package main

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/config"
	"ai-etl-pipeline/internal/db"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/releasecenter"
	"ai-etl-pipeline/internal/retrieval"
	"github.com/google/uuid"
)

const (
	feedbackMaxNote         = 1000
	feedbackHistoryPageSize = 20
)

type feedbackStore interface {
	SaveSnapshot(context.Context, knowledgerepair.AnswerSnapshot) error
	GetSnapshot(context.Context, string, string, string) (knowledgerepair.AnswerSnapshot, error)
	Create(context.Context, string, string, string, string) (knowledgerepair.Feedback, error)
	Get(context.Context, string, string, string) (knowledgerepair.Feedback, error)
	List(context.Context, string, string, *knowledgerepair.FeedbackHistoryCursor, int) ([]knowledgerepair.FeedbackHistoryEntry, error)
	Claim(context.Context, time.Duration, int) (knowledgerepair.Feedback, error)
	Complete(context.Context, knowledgerepair.Feedback, knowledgerepair.FeedbackStatus, json.RawMessage, *knowledgerepair.Case) error
	Retry(context.Context, knowledgerepair.Feedback, int) error
	PurgeExpired(context.Context, int) (int64, error)
}

type feedbackQueries interface {
	ResolveKnowledgeSpace(context.Context, string, query.AccessContext, knowledgecatalog.Capability) (knowledgecatalog.Space, error)
	FeedbackEvidence(context.Context, query.Request, query.AccessContext) (query.Response, error)
}

type answerFeedbackAPI struct {
	store      feedbackStore
	queries    feedbackQueries
	repairs    *knowledgeRepairAPI
	visibility retrieval.VisibilityResolver
	wake       chan struct{}
}

type feedbackAccess struct {
	Role            string `json:"role"`
	ApplicableScope string `json:"applicable_scope,omitempty"`
}

type feedbackOriginal struct {
	Text          string                                     `json:"text"`
	RefusalReason string                                     `json:"refusal_reason,omitempty"`
	Citations     []knowledgerepair.FeedbackCitationIdentity `json:"original_citations,omitempty"`
}

type feedbackSource struct {
	query.SourceContext
	Version    string `json:"document_version_id"`
	Generation string `json:"generation_id"`
}

type feedbackCorrection struct {
	Answer    string           `json:"answer"`
	Citations []feedbackSource `json:"citations"`
}

type feedbackResult struct {
	Status       string                      `json:"status"`
	Correction   *feedbackCorrection         `json:"correction,omitempty"`
	ReviewQueued bool                        `json:"review_queued,omitempty"`
	Resolution   *knowledgerepair.Resolution `json:"resolution,omitempty"`
	closedAt     time.Time
}

type feedbackDetails struct {
	feedbackResult
	Question    string     `json:"question"`
	SubmittedAt time.Time  `json:"submitted_at"`
	ExpiresAt   *time.Time `json:"expires_at"`
}

type feedbackHistoryItem struct {
	ID           string    `json:"id"`
	SpaceID      string    `json:"space_id"`
	Question     string    `json:"question"`
	Status       string    `json:"status"`
	ReviewQueued bool      `json:"review_queued,omitempty"`
	SubmittedAt  time.Time `json:"submitted_at"`
}

type feedbackHistoryPage struct {
	Items      []feedbackHistoryItem `json:"items"`
	NextCursor string                `json:"next_cursor,omitempty"`
}

func registerAnswerFeedback(ctx context.Context, routes *http.ServeMux, pool *db.Pool, queries *query.Service, repairs *knowledgeRepairAPI, visibility retrieval.VisibilityResolver) {
	service := &answerFeedbackAPI{
		store: knowledgerepair.NewFeedbackStore(pool), queries: queries, repairs: repairs, visibility: visibility, wake: make(chan struct{}, 1),
	}
	go service.purgeExpired(ctx)
	if !config.EnvBool("QA_FEEDBACK_ENABLED", false) {
		return
	}
	if repairs.agentURL == "" {
		slog.Error("QA feedback requires the knowledge repair agent")
		return
	}
	queries.WithFeedbackSnapshot(service.saveSnapshot)
	routes.Handle("GET /v1/qa-feedback", requireScopes(auth.ScopeQuery)(http.HandlerFunc(service.handleFeedbackHistory)))
	routes.Handle("/v1/qa-feedback/{answerID}", requireScopes(auth.ScopeQuery)(http.HandlerFunc(service.handleFeedback)))
	go service.run(ctx)
}

func (s *answerFeedbackAPI) handleFeedbackHistory(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor := auth.GetPrincipal(r.Context())
	if actor.TenantID == "" || actor.SubjectID == "" {
		writeError(w, http.StatusUnauthorized, "authenticated user required")
		return
	}
	var before *knowledgerepair.FeedbackHistoryCursor
	if cursor := r.URL.Query().Get("before"); cursor != "" {
		timestamp, id, separated := strings.Cut(cursor, ".")
		micros, timeErr := strconv.ParseInt(timestamp, 10, 64)
		answerID, idErr := uuid.Parse(id)
		if !separated || timeErr != nil || idErr != nil || micros <= 0 || micros > time.Now().Add(24*time.Hour).UnixMicro() {
			writeError(w, http.StatusBadRequest, "invalid feedback cursor")
			return
		}
		before = &knowledgerepair.FeedbackHistoryCursor{SubmittedAt: time.UnixMicro(micros), AnswerID: answerID.String()}
	}
	ctx := r.Context()
	entries, err := s.store.List(ctx, actor.TenantID, actor.SubjectID, before, feedbackHistoryPageSize+1)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	page := feedbackHistoryPage{Items: make([]feedbackHistoryItem, 0, len(entries))}
	if len(entries) > feedbackHistoryPageSize {
		entries = entries[:feedbackHistoryPageSize]
		last := entries[len(entries)-1]
		page.NextCursor = strconv.FormatInt(last.SubmittedAt.UnixMicro(), 10) + "." + last.Snapshot.ID
	}
	for _, entry := range entries {
		if _, err := s.currentAccess(ctx, entry.Snapshot); err != nil {
			if errors.Is(err, knowledgecatalog.ErrForbidden) || errors.Is(err, knowledgecatalog.ErrNotFound) {
				continue
			}
			writeFeedbackError(w, err)
			return
		}
		page.Items = append(page.Items, feedbackHistoryItem{
			ID: entry.Snapshot.ID, SpaceID: entry.Snapshot.SpaceID, Question: entry.Snapshot.Question,
			Status: entry.Status, ReviewQueued: entry.ReviewQueued, SubmittedAt: entry.SubmittedAt,
		})
	}
	writeJSON(w, http.StatusOK, page)
}

func (s *answerFeedbackAPI) saveSnapshot(ctx context.Context, access query.AccessContext, req query.Request, res query.Response, spaceID string) string {
	if access.UserID == "" || res.RefusalReason == query.RefusalSensitiveContent ||
		releasecenter.ContainsSensitiveData(req.Question) || releasecenter.ContainsSensitiveData(res.Answer) {
		return ""
	}
	if utf8.RuneCountInString(req.Question) > 2000 || utf8.RuneCountInString(res.Answer) > 12000 {
		return ""
	}
	citations := make([]feedbackSource, 0, len(res.RetrievedSources))
	for _, source := range res.RetrievedSources {
		source.Content = ""
		citations = append(citations, feedbackSource{SourceContext: source, Version: source.DocumentVersionID, Generation: source.GenerationID})
	}
	original := feedbackOriginal{Text: res.Answer, RefusalReason: res.RefusalReason}
	for _, citation := range res.Citations {
		original.Citations = append(original.Citations, knowledgerepair.FeedbackCitationIdentity{
			DocID: citation.DocID, ChunkID: citation.ChunkID,
			DocumentVersionID: citation.DocumentVersionID, GenerationID: citation.GenerationID,
		})
	}
	answer, _ := json.Marshal(original)
	references, _ := json.Marshal(citations)
	authorization, _ := json.Marshal(feedbackAccess{Role: access.Role, ApplicableScope: req.ApplicableScope})
	now := time.Now().UTC()
	snapshot := knowledgerepair.AnswerSnapshot{
		ID: uuid.NewString(), TenantID: access.TenantID, Subject: access.UserID, SpaceID: spaceID,
		Question: req.Question, Answer: answer, Citations: references, Authorization: authorization,
		CreatedAt: now, ExpiresAt: now.Add(7 * 24 * time.Hour),
	}
	ctx, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if err := s.store.SaveSnapshot(ctx, snapshot); err != nil {
		slog.Warn("could not save QA feedback snapshot")
		return ""
	}
	return snapshot.ID
}

func (s *answerFeedbackAPI) handleFeedback(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "private, no-store")
	actor := auth.GetPrincipal(r.Context())
	if actor.TenantID == "" || actor.SubjectID == "" {
		writeError(w, http.StatusUnauthorized, "authenticated user required")
		return
	}
	answerID, err := uuid.Parse(r.PathValue("answerID"))
	if err != nil {
		writeError(w, http.StatusNotFound, "answer feedback not found")
		return
	}
	ctx := r.Context()
	var item knowledgerepair.Feedback
	switch r.Method {
	case http.MethodPost:
		var input struct {
			Note string `json:"note"`
		}
		if !decodeJSONBody(w, r, &input, 8<<10, "invalid feedback") {
			return
		}
		input.Note = strings.TrimSpace(input.Note)
		if utf8.RuneCountInString(input.Note) > feedbackMaxNote || strings.ContainsRune(input.Note, 0) || releasecenter.ContainsSensitiveData(input.Note) {
			writeError(w, http.StatusBadRequest, "feedback note is too long or contains sensitive information")
			return
		}
		snapshot, snapshotErr := s.store.GetSnapshot(ctx, actor.TenantID, actor.SubjectID, answerID.String())
		if snapshotErr != nil {
			writeFeedbackError(w, snapshotErr)
			return
		}
		if _, err := s.currentAccess(ctx, snapshot); err != nil {
			writeFeedbackError(w, err)
			return
		}
		item, err = s.store.Create(ctx, actor.TenantID, actor.SubjectID, answerID.String(), input.Note)
		if err == nil {
			select {
			case s.wake <- struct{}{}:
			default:
			}
		}
	case http.MethodGet:
		item, err = s.store.Get(ctx, actor.TenantID, actor.SubjectID, answerID.String())
	default:
		w.Header().Set("Allow", "GET, POST")
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	access, err := s.currentAccess(ctx, item.Snapshot)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	result, err := s.visibleResult(ctx, item, access)
	if err != nil {
		writeFeedbackError(w, err)
		return
	}
	details := feedbackDetails{feedbackResult: result, Question: item.Snapshot.Question, SubmittedAt: item.CreatedAt}
	if item.RepairID == "" {
		details.ExpiresAt = &item.Snapshot.ExpiresAt
	} else if !result.closedAt.IsZero() {
		expires := result.closedAt.Add(knowledgerepair.MaxAnswerSnapshotAge)
		details.ExpiresAt = &expires
	}
	if r.Method == http.MethodPost && (result.Status == "queued" || result.Status == "running") {
		writeJSON(w, http.StatusAccepted, details)
		return
	}
	writeJSON(w, http.StatusOK, details)
}

func writeFeedbackError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, knowledgerepair.ErrNotFound):
		writeError(w, http.StatusNotFound, "answer feedback not found")
	case errors.Is(err, knowledgecatalog.ErrForbidden), errors.Is(err, knowledgecatalog.ErrNotFound):
		writeError(w, http.StatusForbidden, "answer feedback no longer accessible")
	default:
		writeError(w, http.StatusServiceUnavailable, "answer feedback temporarily unavailable")
	}
}

func (s *answerFeedbackAPI) currentAccess(ctx context.Context, snapshot knowledgerepair.AnswerSnapshot) (query.AccessContext, error) {
	user, found, err := s.repairs.users.GetByID(ctx, snapshot.Subject)
	if err != nil {
		return query.AccessContext{}, err
	}
	if !found || !user.Active || user.TenantID != snapshot.TenantID ||
		!hasScope(auth.ScopesForRole(user.Role), auth.ScopeQuery) {
		return query.AccessContext{}, knowledgecatalog.ErrForbidden
	}
	var previous feedbackAccess
	if err := json.Unmarshal(snapshot.Authorization, &previous); err != nil {
		return query.AccessContext{}, err
	}
	role := user.Role
	if len(query.AllowedPermissionsForRole(previous.Role)) < len(query.AllowedPermissionsForRole(role)) {
		role = previous.Role
	}
	access := query.AccessContext{TenantID: user.TenantID, Role: role, UserID: user.ID}
	_, err = s.queries.ResolveKnowledgeSpace(ctx, snapshot.SpaceID, access, knowledgecatalog.CapabilityQuery)
	return access, err
}

func (s *answerFeedbackAPI) visibleResult(ctx context.Context, item knowledgerepair.Feedback, access query.AccessContext) (feedbackResult, error) {
	switch item.Status {
	case knowledgerepair.FeedbackPending:
		return feedbackResult{Status: "queued"}, nil
	case knowledgerepair.FeedbackRunning:
		return feedbackResult{Status: "running"}, nil
	}
	if item.RepairID != "" {
		repair, err := s.repairs.store.Get(ctx, item.Snapshot.TenantID, item.RepairID)
		if err != nil {
			return feedbackResult{}, err
		}
		if repair.Status == "closed" {
			result := feedbackResult{Status: "resolved", closedAt: repair.UpdatedAt}
			if resolution := repair.Resolution; resolution != nil && !releasecenter.ContainsSensitiveData(resolution.Reason) {
				result.Resolution = &knowledgerepair.Resolution{Outcome: resolution.Outcome, Reason: resolution.Reason}
			}
			return result, nil
		}
		return feedbackResult{Status: "needs_review", ReviewQueued: true}, nil
	}
	if item.Status == knowledgerepair.FeedbackFailed {
		return feedbackResult{Status: "failed"}, nil
	}
	var result feedbackResult
	if err := json.Unmarshal(item.Result, &result); err != nil {
		return feedbackResult{}, err
	}
	if result.Status == "confirmed" {
		var originals []feedbackSource
		if err := json.Unmarshal(item.Snapshot.Citations, &originals); err != nil {
			return feedbackResult{}, err
		}
		if visible, err := s.feedbackSourcesVisible(ctx, access, item.Snapshot.SpaceID, originals, nil); err != nil {
			return feedbackResult{}, err
		} else if !visible {
			return feedbackResult{Status: "needs_review"}, nil
		}
	}
	if result.Correction != nil {
		for _, source := range result.Correction.Citations {
			ok, err := s.currentSource(ctx, access, item.Snapshot.SpaceID, source)
			if err != nil {
				return feedbackResult{}, err
			}
			if !ok {
				return feedbackResult{Status: "needs_review"}, nil
			}
		}
	}
	return result, nil
}
