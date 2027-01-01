package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"

	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/indexmanifest"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/retrieval"
	"github.com/google/uuid"
)

var errRepairDocumentNotFound = errors.New("document not found")

type repairRun struct {
	ctx             context.Context
	actor           auth.Principal
	spaceID         string
	question        string
	applicableScope string
	mu              sync.Mutex
	attempts        int
	probed          bool
	evidence        []knowledgerepair.Evidence
}

func (r *repairRun) snapshot() []knowledgerepair.Evidence {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]knowledgerepair.Evidence(nil), r.evidence...)
}

type repairToolInput struct {
	Name       string `json:"name"`
	Query      string `json:"query,omitempty"`
	DocumentID string `json:"document_id,omitempty"`
}

func (t repairToolInput) valid() bool {
	switch t.Name {
	case "search":
		return t.Query != "" && utf8.RuneCountInString(t.Query) <= 1000 && t.DocumentID == ""
	case "document":
		return t.DocumentID != "" && len(t.DocumentID) <= 256 && t.Query == ""
	case "probe":
		return t.Query == "" && t.DocumentID == ""
	default:
		return false
	}
}

func (s *knowledgeRepairAPI) handleTool(w http.ResponseWriter, r *http.Request) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || len(token) != 72 {
		writeError(w, http.StatusUnauthorized, "invalid repair tool token")
		return
	}
	s.runsMu.Lock()
	run := s.runs[token]
	s.runsMu.Unlock()
	if run == nil || run.ctx.Err() != nil {
		writeError(w, http.StatusUnauthorized, "invalid repair tool token")
		return
	}
	var input repairToolInput
	if !decodeJSONBody(w, r, &input, 8<<10, "invalid repair tool input") {
		return
	}
	input.Query = strings.TrimSpace(input.Query)
	input.DocumentID = strings.TrimSpace(input.DocumentID)
	if !input.valid() {
		writeError(w, http.StatusBadRequest, "invalid repair tool arguments")
		return
	}
	if !run.mu.TryLock() {
		writeError(w, http.StatusTooManyRequests, "another tool is running")
		return
	}
	defer run.mu.Unlock()
	if run.ctx.Err() != nil {
		writeError(w, http.StatusUnauthorized, "invalid repair tool token")
		return
	}
	if run.attempts >= 5 || (input.Name == "probe" && run.probed) {
		writeError(w, http.StatusTooManyRequests, "repair tool budget exhausted")
		return
	}
	run.attempts++
	ctx, cancel := context.WithCancel(run.ctx)
	stop := context.AfterFunc(r.Context(), cancel)
	defer stop()
	defer cancel()
	var (
		data any
		err  error
	)
	switch input.Name {
	case "search":
		data, err = s.repairSearch(ctx, run, input.Query)
	case "document":
		data, err = s.repairDocument(ctx, run, input.DocumentID)
	case "probe":
		run.probed = true
		data, err = s.runProbe(ctx, run.question, run.spaceID, run.applicableScope, query.AccessContext{
			TenantID: run.actor.TenantID, UserID: run.actor.SubjectID, Role: run.actor.Role,
		})
	}
	if errors.Is(err, errRepairDocumentNotFound) {
		writeError(w, http.StatusNotFound, "document not found in repair space")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "repair evidence tool failed")
		return
	}
	raw, err := json.Marshal(data)
	if err != nil || len(raw) > 47<<10 {
		writeError(w, http.StatusServiceUnavailable, "repair evidence too large")
		return
	}
	evidence := knowledgerepair.Evidence{ID: uuid.NewString(), Name: input.Name, Data: raw}
	run.evidence = append(run.evidence, evidence)
	writeJSON(w, http.StatusOK, struct {
		EvidenceID string          `json:"evidence_id"`
		Data       json.RawMessage `json:"data"`
	}{EvidenceID: evidence.ID, Data: raw})
}

type repairDocumentView struct {
	DocID             string `json:"doc_id"`
	FileName          string `json:"file_name"`
	PublicationStatus string `json:"publication_status"`
	Status            string `json:"status"`
	DocStatus         string `json:"doc_status"`
	Owner             string `json:"owner,omitempty"`
	UploadedBy        string `json:"uploaded_by,omitempty"`
	EffectiveDate     string `json:"effective_date,omitempty"`
}

func repairDocSummary(doc docstore.Document) repairDocumentView {
	view := repairDocumentView{
		DocID: doc.DocID, FileName: doc.FileName, PublicationStatus: doc.PublicationStatus,
		Status: doc.Status, DocStatus: doc.DocStatus, Owner: doc.Owner, UploadedBy: doc.UploadedByName,
	}
	if !doc.EffectiveDate.IsZero() {
		view.EffectiveDate = doc.EffectiveDate.Format("2006-01-02")
	}
	return view
}

func repairDocumentVisible(doc docstore.Document, tenant, space, role string) bool {
	return doc.TenantID == tenant && doc.KnowledgeSpaceID == space &&
		doc.DeletionStatus != "pending" && permissionAllowed(role, doc.Permission)
}

func (s *knowledgeRepairAPI) repairSearch(ctx context.Context, run *repairRun, question string) (any, error) {
	hits, err := s.searcher.Search(ctx, retrieval.SearchRequest{
		Question: question, Limit: 8, TenantID: run.actor.TenantID, KnowledgeBaseID: run.spaceID,
		ApplicableScope: strings.TrimSpace(run.applicableScope), AllowedPermissions: query.AllowedPermissionsForRole(run.actor.Role),
	})
	if err != nil {
		return nil, err
	}
	refs := make([]indexmanifest.GenerationReference, len(hits))
	for index, hit := range hits {
		refs[index] = indexmanifest.GenerationReference{
			DocumentID: hit.DocID, DocumentVersionID: hit.DocumentVersionID, GenerationID: hit.GenerationID,
		}
	}
	visible := []bool{}
	if len(refs) > 0 {
		visible, err = s.visibility.ResolveDocumentContentVisibility(ctx, run.actor.TenantID, refs)
		if err != nil || len(visible) != len(refs) {
			return nil, errors.New("search publication visibility unavailable")
		}
	}
	items := make([]knowledgerepair.Citation, 0, 8)
	for index, hit := range hits {
		if !visible[index] {
			continue
		}
		doc, found, err := s.docs.Get(ctx, run.actor.TenantID, hit.DocID)
		if err != nil {
			return nil, err
		}
		if !found || !repairDocumentVisible(doc, run.actor.TenantID, run.spaceID, run.actor.Role) ||
			doc.PublicationStatus != "published" || doc.DocStatus == "superseded" || doc.DocStatus == "archived" {
			continue
		}
		items = append(items, knowledgerepair.Citation{
			DocID: hit.DocID, ChunkID: hit.ChunkID, FileName: doc.FileName, Content: repairExcerpt(hit.Content, 500),
			DocumentVersionID: hit.DocumentVersionID, GenerationID: hit.GenerationID,
		})
	}
	registry, _, err := s.docs.List(ctx, docstore.ListQuery{
		TenantID: run.actor.TenantID, KnowledgeSpaceIDs: []string{run.spaceID}, Search: question,
		Permissions: query.AllowedPermissionsForRole(run.actor.Role), Limit: 8,
	})
	if err != nil {
		return nil, err
	}
	matches := make([]repairDocumentView, 0, len(registry))
	for _, doc := range registry {
		if repairDocumentVisible(doc, run.actor.TenantID, run.spaceID, run.actor.Role) {
			matches = append(matches, repairDocSummary(doc))
		}
	}
	return struct {
		Hits    []knowledgerepair.Citation `json:"hits"`
		Matches []repairDocumentView       `json:"registry_matches"`
	}{Hits: items, Matches: matches}, nil
}

func (s *knowledgeRepairAPI) repairDocument(ctx context.Context, run *repairRun, id string) (any, error) {
	doc, found, err := s.docs.Get(ctx, run.actor.TenantID, id)
	if err != nil {
		return nil, err
	}
	if !found || !repairDocumentVisible(doc, run.actor.TenantID, run.spaceID, run.actor.Role) {
		return nil, errRepairDocumentNotFound
	}
	pair, _, err := s.releases.CurrentReleasePair(ctx, run.actor.TenantID, id)
	if err != nil {
		return nil, err
	}
	evidence := struct {
		repairDocumentView
		PublishedVersionID  string `json:"published_version_id,omitempty"`
		PublishedGeneration string `json:"published_generation_id,omitempty"`
		PreviousVersionID   string `json:"previous_version_id,omitempty"`
		PreviousGeneration  string `json:"previous_generation_id,omitempty"`
		ReleaseRequestID    string `json:"candidate_release_request_id,omitempty"`
		ReleaseRequestState string `json:"candidate_release_request_state,omitempty"`
	}{
		repairDocumentView: repairDocSummary(doc),
		PublishedVersionID: pair.PublishedVersionID, PublishedGeneration: pair.PublishedGenerationID,
		PreviousVersionID: pair.PreviousVersionID, PreviousGeneration: pair.PreviousGenerationID,
	}
	candidate, found, err := s.releases.CurrentCandidate(ctx, run.actor.TenantID, id)
	if err != nil {
		return nil, err
	}
	if found {
		request, ok, err := s.requests.FindRequestByCandidate(ctx, run.actor.TenantID, candidate)
		if err != nil {
			return nil, err
		}
		if ok {
			evidence.ReleaseRequestID = request.ID
			evidence.ReleaseRequestState = string(request.State)
		}
	}
	return evidence, nil
}

func (s *knowledgeRepairAPI) runProbe(ctx context.Context, question, spaceID, applicableScope string, access query.AccessContext) (knowledgerepair.Probe, error) {
	response, err := s.queries.Ask(ctx, query.Request{Question: question, KnowledgeSpaceID: spaceID, ApplicableScope: applicableScope}, access)
	if err != nil {
		return knowledgerepair.Probe{}, err
	}
	probe := knowledgerepair.Probe{Answer: response.Answer, RefusalReason: response.RefusalReason,
		Citations: make([]knowledgerepair.Citation, 0, len(response.Citations))}
	for _, source := range response.Citations {
		probe.Citations = append(probe.Citations, knowledgerepair.Citation{
			DocID: source.DocID, ChunkID: source.ChunkID, FileName: source.FileName, Content: repairExcerpt(source.Content, 500),
			DocumentVersionID: source.DocumentVersionID, GenerationID: source.GenerationID,
		})
	}
	return probe, nil
}

func repairExcerpt(text string, limit int) string {
	count := 0
	for index := range text {
		if count == limit {
			return text[:index] + "…"
		}
		count++
	}
	return text
}
