package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"ai-etl-pipeline/internal/audit"
	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/config"
	"ai-etl-pipeline/internal/db"
	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/publicationworkflow"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/releasecenter"
	"ai-etl-pipeline/internal/userstore"
	"github.com/google/uuid"
)

const repairTimeout = 50 * time.Second

type repairReleaseReader interface {
	CurrentReleasePair(context.Context, string, string) (publicationworkflow.ReleasePair, bool, error)
	CurrentCandidate(context.Context, string, string) (publicationworkflow.Candidate, bool, error)
}

type repairRequests interface {
	GetRequest(context.Context, string, string) (releasecenter.ReleaseRequest, error)
	FindRequestByCandidate(context.Context, string, publicationworkflow.Candidate) (releasecenter.ReleaseRequest, bool, error)
}

type repairQueries interface {
	Ask(context.Context, query.Request, query.AccessContext) (query.Response, error)
}

type knowledgeRepairAPI struct {
	store      *knowledgerepair.Store
	queries    repairQueries
	catalog    *knowledgecatalog.Catalog
	docs       docstore.Store
	searcher   documentSearcher
	visibility documentContentVisibility
	releases   repairReleaseReader
	requests   repairRequests
	users      userstore.Store
	audits     audit.Store
	client     *http.Client
	agentURL   string
	agentToken string
	operation  chan struct{}
	runsMu     sync.Mutex
	runs       map[string]*repairRun
}

func registerKnowledgeRepairRoutes(apiV1, mux *http.ServeMux, pool *db.Pool, qs *query.Service,
	catalog *knowledgecatalog.Catalog, docs docstore.Store, searcher documentSearcher,
	visibility documentContentVisibility, releases *publicationworkflow.PostgresPublication,
	requests *releasecenter.PostgresStore, users userstore.Store, audits audit.Store,
) *knowledgeRepairAPI {
	baseURL := strings.TrimRight(strings.TrimSpace(config.EnvStr("KNOWLEDGE_REPAIR_URL", "")), "/")
	token := config.EnvSecret("KNOWLEDGE_REPAIR_TOKEN", "")
	agent, err := url.Parse(baseURL)
	if baseURL != "" && (err != nil || (agent.Scheme != "http" && agent.Scheme != "https") ||
		agent.Host == "" || agent.User != nil || agent.RawQuery != "" || agent.Fragment != "" || token == "") {
		slog.Error("knowledge repair agent configuration invalid")
		baseURL = ""
	}
	service := &knowledgeRepairAPI{
		store: knowledgerepair.NewStore(pool), queries: qs, catalog: catalog, docs: docs,
		searcher: searcher, visibility: visibility, releases: releases, requests: requests, users: users,
		audits: audits, agentURL: baseURL, agentToken: token, operation: make(chan struct{}, 1),
		runs: make(map[string]*repairRun),
		client: &http.Client{
			Timeout: repairTimeout,
			CheckRedirect: func(*http.Request, []*http.Request) error {
				return http.ErrUseLastResponse
			},
		},
	}
	apiV1.Handle("/v1/knowledge-repairs", requireScopes(auth.ScopeAdmin)(http.HandlerFunc(service.handleCases)))
	apiV1.Handle("/v1/knowledge-repairs/{id}", requireScopes(auth.ScopeAdmin)(http.HandlerFunc(service.handleCase)))
	apiV1.Handle("/v1/knowledge-repairs/{id}/{action}", requireScopes(auth.ScopeAdmin)(http.HandlerFunc(service.handleCase)))
	mux.HandleFunc("POST /internal/knowledge-repair/tool", service.handleTool)
	return service
}

func repairAdmin(w http.ResponseWriter, r *http.Request) (auth.Principal, bool) {
	principal := auth.GetPrincipal(r.Context())
	if principal.Role != "admin" || principal.TenantID == "" || principal.SubjectID == "" {
		writeError(w, http.StatusForbidden, "tenant administrator required")
		return auth.Principal{}, false
	}
	return principal, true
}

func (s *knowledgeRepairAPI) authorizeSpace(w http.ResponseWriter, ctx context.Context, actor auth.Principal, id string) bool {
	if id == "" || id == "user-uploads" || len(id) > 64 {
		writeError(w, http.StatusBadRequest, "a managed knowledge space is required")
		return false
	}
	space, found, err := s.catalog.Space(ctx, actor.TenantID, id)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "knowledge space unavailable")
		return false
	}
	if !found || !space.Active || space.TenantID != actor.TenantID {
		writeError(w, http.StatusNotFound, "knowledge space not found")
		return false
	}
	return true
}

func (s *knowledgeRepairAPI) handleCases(w http.ResponseWriter, r *http.Request) {
	actor, ok := repairAdmin(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	switch r.Method {
	case http.MethodGet:
		space := strings.TrimSpace(r.URL.Query().Get("space_id"))
		if space != "" && !s.authorizeSpace(w, ctx, actor, space) {
			return
		}
		var offset int
		if value := r.URL.Query().Get("offset"); value != "" {
			var err error
			offset, err = strconv.Atoi(value)
			if err != nil || offset < 0 {
				writeError(w, http.StatusBadRequest, "offset must be a nonnegative integer")
				return
			}
		}
		status := r.URL.Query().Get("status")
		switch status {
		case "":
			status = "all"
		case "active", "all", "closed", "open", "diagnosing", "diagnosed", "diagnosis_failed", "verifying", "verified", "verification_failed":
		default:
			writeError(w, http.StatusBadRequest, "unknown repair status")
			return
		}
		items, err := s.store.List(ctx, actor.TenantID, space, status, offset)
		if err != nil {
			writeRepairStoreError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, items)
	case http.MethodPost:
		var input struct {
			SpaceID        string `json:"space_id"`
			Question       string `json:"question"`
			ExpectedAnswer string `json:"expected_answer"`
		}
		if !decodeJSONBody(w, r, &input, 32<<10, "invalid repair case") {
			return
		}
		input.SpaceID = strings.TrimSpace(input.SpaceID)
		input.Question = strings.TrimSpace(input.Question)
		input.ExpectedAnswer = strings.TrimSpace(input.ExpectedAnswer)
		if input.Question == "" || utf8.RuneCountInString(input.Question) > 2000 ||
			utf8.RuneCountInString(input.ExpectedAnswer) > 2000 {
			writeError(w, http.StatusBadRequest, "question is required and text fields allow up to 2000 characters")
			return
		}
		if !s.authorizeSpace(w, ctx, actor, input.SpaceID) {
			return
		}
		item, err := s.store.Create(ctx, actor.TenantID, knowledgerepair.Case{
			ID: uuid.NewString(), SpaceID: input.SpaceID, Question: input.Question, ExpectedAnswer: input.ExpectedAnswer,
		})
		if err != nil {
			writeRepairStoreError(w, err)
			return
		}
		s.auditCase(ctx, actor, item, "create", audit.ResultSuccess)
		writeJSON(w, http.StatusCreated, item)
	default:
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
	}
}

func (s *knowledgeRepairAPI) handleCase(w http.ResponseWriter, r *http.Request) {
	actor, ok := repairAdmin(w, r)
	if !ok {
		return
	}
	id, err := uuid.Parse(r.PathValue("id"))
	if err != nil {
		writeError(w, http.StatusNotFound, knowledgerepair.ErrNotFound.Error())
		return
	}
	item, err := s.store.Get(r.Context(), actor.TenantID, id.String())
	if err != nil {
		writeRepairStoreError(w, err)
		return
	}
	action := r.PathValue("action")
	if action == "" && r.Method == http.MethodGet {
		writeJSON(w, http.StatusOK, item)
		return
	}
	if r.Method != http.MethodPost || action == "" {
		writeError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !s.authorizeSpace(w, r.Context(), actor, item.SpaceID) {
		return
	}
	switch action {
	case "diagnose":
		s.diagnose(w, r, actor, item)
	case "triage":
		s.triage(w, r, actor, item)
	case "verify":
		s.verify(w, r, actor, item)
	case "close":
		var input struct {
			TriageID       string `json:"triage_id"`
			VerificationID string `json:"verification_id"`
			Reason         string `json:"reason"`
		}
		if !decodeJSONBody(w, r, &input, defaultJSONBodyBytes, "invalid repair confirmation") {
			return
		}
		input.Reason = strings.TrimSpace(input.Reason)
		if _, err := uuid.Parse(input.TriageID); err != nil || len(input.VerificationID) > 64 || !validRepairNote(input.Reason) {
			writeError(w, http.StatusBadRequest, "triage ID and a shareable conclusion up to 1000 characters are required")
			return
		}
		item, changed, err := s.store.Close(r.Context(), actor.TenantID, item.ID, input.TriageID, input.VerificationID, input.Reason)
		if err != nil {
			writeRepairStoreError(w, err)
			return
		}
		if changed {
			s.auditCase(r.Context(), actor, item, "close", audit.ResultSuccess)
		}
		writeJSON(w, http.StatusOK, item)
	default:
		writeError(w, http.StatusNotFound, "unknown repair action")
	}
}

func writeRepairStoreError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, knowledgerepair.ErrNotFound):
		writeError(w, http.StatusNotFound, knowledgerepair.ErrNotFound.Error())
	case errors.Is(err, knowledgerepair.ErrOriginalUnavailable):
		writeError(w, http.StatusConflict, knowledgerepair.ErrOriginalUnavailable.Error())
	case errors.Is(err, knowledgerepair.ErrConflict):
		writeError(w, http.StatusConflict, knowledgerepair.ErrConflict.Error())
	default:
		slog.Error("knowledge repair store", "error", err)
		writeError(w, http.StatusServiceUnavailable, "repair store unavailable")
	}
}

func (s *knowledgeRepairAPI) admit(w http.ResponseWriter) bool {
	select {
	case s.operation <- struct{}{}:
		return true
	default:
		writeError(w, http.StatusTooManyRequests, "a knowledge repair operation is in progress")
		return false
	}
}

func (s *knowledgeRepairAPI) auditCase(ctx context.Context, actor auth.Principal, item knowledgerepair.Case, action, result string) {
	recordAudit(ctx, s.audits, audit.Entry{
		TenantID: actor.TenantID, ActorUserID: actor.SubjectID, ActorRole: actor.Role,
		Action: "knowledge_repair_" + action, ResourceType: "knowledge_repair", ResourceID: item.ID,
		Result: result, Detail: map[string]any{"space_id": item.SpaceID, "status": item.Status},
	})
}

func (s *knowledgeRepairAPI) finish(w http.ResponseWriter, actor auth.Principal, item knowledgerepair.Case, runID, action string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	finished, err := s.store.Finish(ctx, actor.TenantID, item.ID, runID, item)
	if err != nil {
		writeRepairStoreError(w, err)
		return
	}
	result := audit.ResultSuccess
	if finished.Error != "" {
		result = audit.ResultFailure
	}
	s.auditCase(ctx, actor, finished, action, result)
	writeJSON(w, http.StatusOK, finished)
}

func (s *knowledgeRepairAPI) diagnose(w http.ResponseWriter, r *http.Request, actor auth.Principal, item knowledgerepair.Case) {
	if item.Status == "verified" || item.Status == "closed" {
		writeRepairStoreError(w, knowledgerepair.ErrConflict)
		return
	}
	if s.agentURL == "" {
		writeError(w, http.StatusServiceUnavailable, "knowledge repair agent is disabled")
		return
	}
	if !s.admit(w) {
		return
	}
	defer func() { <-s.operation }()
	ctx, cancel := context.WithTimeout(r.Context(), repairTimeout)
	defer cancel()
	runID := uuid.NewString()
	item, err := s.store.Begin(ctx, actor.TenantID, item.ID, runID, "diagnosing", "", "")
	if err != nil {
		writeRepairStoreError(w, err)
		return
	}
	run := &repairRun{
		ctx: ctx, actor: actor, spaceID: item.SpaceID, question: item.Question, applicableScope: item.ApplicableScope,
	}
	token := uuid.NewString() + uuid.NewString()
	s.runsMu.Lock()
	s.runs[token] = run
	s.runsMu.Unlock()
	result, err := s.callAgent(ctx, item, token)
	cancel()
	s.runsMu.Lock()
	delete(s.runs, token)
	s.runsMu.Unlock()

	item.Evidence = run.snapshot()
	item.Verification = nil
	item.Diagnosis = nil
	if err == nil && repairDiagnosisValid(result, item.Evidence) {
		item.Diagnosis = &result
		item.Status = "diagnosed"
	} else {
		item.Status = "diagnosis_failed"
		item.Error = "Agent diagnosis failed or returned invalid evidence. Retry diagnosis."
	}
	s.finish(w, actor, item, runID, "diagnose")
}

func (s *knowledgeRepairAPI) callAgent(ctx context.Context, item knowledgerepair.Case, token string) (knowledgerepair.Diagnosis, error) {
	payload, err := json.Marshal(struct {
		SpaceID        string `json:"space_id"`
		Question       string `json:"question"`
		ExpectedAnswer string `json:"expected_answer,omitempty"`
		ToolToken      string `json:"tool_token"`
	}{SpaceID: item.SpaceID, Question: item.Question, ExpectedAnswer: item.ExpectedAnswer, ToolToken: token})
	if err != nil {
		return knowledgerepair.Diagnosis{}, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, s.agentURL+"/v1/diagnose", bytes.NewReader(payload))
	if err != nil {
		return knowledgerepair.Diagnosis{}, err
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-Internal-Token", s.agentToken)
	response, err := s.client.Do(request)
	if err != nil {
		return knowledgerepair.Diagnosis{}, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return knowledgerepair.Diagnosis{}, errors.New("agent returned a failure status")
	}
	const limit = 32 << 10
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil || len(raw) > limit {
		return knowledgerepair.Diagnosis{}, errors.New("agent response unreadable or too large")
	}
	var diagnosis knowledgerepair.Diagnosis
	err = json.Unmarshal(raw, &diagnosis)
	return diagnosis, err
}

func repairDiagnosisValid(value knowledgerepair.Diagnosis, evidence []knowledgerepair.Evidence) bool {
	switch value.Disposition {
	case "missing_authoritative_source", "awaiting_publication", "stale_reference", "knowledge_gap", "no_issue", "inconclusive":
	default:
		return false
	}
	if strings.TrimSpace(value.Summary) == "" || strings.TrimSpace(value.Recommendation) == "" ||
		len(value.ToolCalls) != len(evidence) || len(value.EvidenceIDs) > len(evidence) {
		return false
	}
	ids := make(map[string]bool, len(evidence))
	for index, entry := range evidence {
		if value.ToolCalls[index].EvidenceID != entry.ID || value.ToolCalls[index].Name != entry.Name {
			return false
		}
		ids[entry.ID] = true
	}
	for _, id := range value.EvidenceIDs {
		if !ids[id] {
			return false
		}
		delete(ids, id)
	}
	return value.Disposition == "inconclusive" || len(value.EvidenceIDs) > 0
}
