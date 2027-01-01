package main

import (
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"ai-etl-pipeline/internal/audit"
	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/releasecenter"
	"github.com/google/uuid"
)

func validRepairNote(text string) bool {
	return text != "" && utf8.RuneCountInString(text) <= 1000 &&
		!strings.ContainsRune(text, 0) && !releasecenter.ContainsSensitiveData(text)
}

func (s *knowledgeRepairAPI) triage(w http.ResponseWriter, r *http.Request, actor auth.Principal, item knowledgerepair.Case) {
	var input struct {
		UpdatedAt        time.Time `json:"case_updated_at"`
		Action           string    `json:"action"`
		Note             string    `json:"note"`
		ReleaseRequestID string    `json:"release_request_id"`
	}
	if !decodeJSONBody(w, r, &input, defaultJSONBodyBytes, "invalid repair triage") {
		return
	}
	input.Note = strings.TrimSpace(input.Note)
	input.ReleaseRequestID = strings.TrimSpace(input.ReleaseRequestID)
	if input.UpdatedAt.IsZero() || !validRepairNote(input.Note) || len(input.ReleaseRequestID) > 128 ||
		(input.Action != knowledgerepair.ActionPublication && input.ReleaseRequestID != "") {
		writeError(w, http.StatusBadRequest, "case revision and a triage note up to 1000 characters are required")
		return
	}
	switch input.Action {
	case knowledgerepair.ActionPublication, knowledgerepair.ActionNoChange, knowledgerepair.ActionAwaitingSource,
		knowledgerepair.ActionRetrieval, knowledgerepair.ActionNotDetermined:
	default:
		writeError(w, http.StatusBadRequest, "unknown repair action")
		return
	}
	ctx := r.Context()
	if input.ReleaseRequestID != "" {
		request, err := s.requests.GetRequest(ctx, actor.TenantID, input.ReleaseRequestID)
		if errors.Is(err, releasecenter.ErrRequestNotFound) {
			writeError(w, http.StatusNotFound, "release request not found")
			return
		}
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "release request unavailable")
			return
		}
		document, found, err := s.docs.Get(ctx, actor.TenantID, request.Candidate.DocumentID)
		if err != nil {
			writeError(w, http.StatusServiceUnavailable, "release document unavailable")
			return
		}
		if !found || !repairDocumentVisible(document, actor.TenantID, item.SpaceID, actor.Role) ||
			document.DocStatus != "active" || document.DeletionStatus != "active" || request.State == releasecenter.RequestRejected {
			writeError(w, http.StatusConflict, "link an active release request from the repair space")
			return
		}
		if request.State == releasecenter.RequestPublished {
			pair, found, err := s.releases.CurrentReleasePair(ctx, actor.TenantID, request.Candidate.DocumentID)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "release version unavailable")
				return
			}
			if !found || pair.PublishedVersionID != request.Candidate.DocumentVersionID || pair.PublishedGenerationID != request.Candidate.GenerationID {
				writeError(w, http.StatusConflict, "published release is no longer current")
				return
			}
		} else {
			candidate, found, err := s.releases.CurrentCandidate(ctx, actor.TenantID, request.Candidate.DocumentID)
			if err != nil {
				writeError(w, http.StatusServiceUnavailable, "release candidate unavailable")
				return
			}
			if !found || candidate != request.Candidate {
				writeError(w, http.StatusConflict, "linked request must match the current release candidate")
				return
			}
		}
	}
	item, changed, err := s.store.SaveTriage(ctx, actor.TenantID, item.ID, input.UpdatedAt, knowledgerepair.Triage{
		ID: uuid.NewString(), Action: input.Action, Note: input.Note, ReleaseRequestID: input.ReleaseRequestID,
	})
	if err != nil {
		writeRepairStoreError(w, err)
		return
	}
	if changed {
		s.auditCase(ctx, actor, item, "triage", audit.ResultSuccess)
	}
	writeJSON(w, http.StatusOK, item)
}
