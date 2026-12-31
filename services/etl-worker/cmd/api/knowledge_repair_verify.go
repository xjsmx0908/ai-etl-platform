package main

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"ai-etl-pipeline/internal/auth"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/publicationworkflow"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/releasecenter"
	"github.com/google/uuid"
)

func (s *knowledgeRepairAPI) verify(w http.ResponseWriter, r *http.Request, actor auth.Principal, item knowledgerepair.Case) {
	var input struct {
		ReleaseRequestID string `json:"release_request_id"`
		Username         string `json:"username"`
		ExpectedAnswer   string `json:"expected_answer"`
	}
	if !decodeJSONBody(w, r, &input, defaultJSONBodyBytes, "invalid repair verification") {
		return
	}
	input.ReleaseRequestID = strings.TrimSpace(input.ReleaseRequestID)
	input.Username = strings.TrimSpace(input.Username)
	input.ExpectedAnswer = strings.TrimSpace(input.ExpectedAnswer)
	if input.ReleaseRequestID == "" || len(input.ReleaseRequestID) > 128 ||
		input.Username == "" || len(input.Username) > 128 ||
		utf8.RuneCountInString(input.ExpectedAnswer) > 2000 ||
		(input.ExpectedAnswer == "" && item.ExpectedAnswer == "") {
		writeError(w, http.StatusBadRequest, "published request ID, member username and expected answer are required")
		return
	}
	if item.Diagnosis == nil || item.Status == "closed" {
		writeError(w, http.StatusConflict, "repair case must have a diagnosis and be open for verification")
		return
	}
	if !s.admit(w) {
		return
	}
	defer func() { <-s.operation }()
	ctx, cancel := context.WithTimeout(r.Context(), repairTimeout)
	defer cancel()
	request, err := s.requests.GetRequest(ctx, actor.TenantID, input.ReleaseRequestID)
	if errors.Is(err, releasecenter.ErrRequestNotFound) {
		writeError(w, http.StatusNotFound, "release request not found")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "release request unavailable")
		return
	}
	if request.State != releasecenter.RequestPublished {
		writeError(w, http.StatusConflict, "release request must be published")
		return
	}
	access, err := s.memberAccess(ctx, actor.TenantID, item.SpaceID, input.Username)
	if errors.Is(err, knowledgecatalog.ErrForbidden) || errors.Is(err, knowledgecatalog.ErrNotFound) {
		writeError(w, http.StatusForbidden, "an active non-admin member of this space is required")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not check space membership")
		return
	}
	current, err := s.releaseUsableByMember(ctx, access, item.SpaceID, request.Candidate)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "release version unavailable")
		return
	}
	if !current {
		writeError(w, http.StatusConflict, "target release must be current and visible to the member in this space")
		return
	}

	runID := uuid.NewString()
	item, err = s.store.Begin(ctx, actor.TenantID, item.ID, runID, "verifying", input.ExpectedAnswer)
	if err != nil {
		writeRepairStoreError(w, err)
		return
	}
	item.Status = "verification_failed"
	item.Verification = nil
	probe, err := s.runProbe(ctx, item.Question, item.SpaceID, item.ApplicableScope, access)
	if err != nil {
		item.Error = "Member query failed. Retry verification."
		s.finish(w, actor, item, runID, "verify")
		return
	}
	item.Verification = &knowledgerepair.Verification{
		ID:               runID,
		ReleaseRequestID: request.ID, Username: input.Username, DocumentID: request.Candidate.DocumentID,
		DocumentVersionID: request.Candidate.DocumentVersionID, GenerationID: request.Candidate.GenerationID,
		Probe: probe, VerifiedAt: time.Now().UTC(),
	}
	latestAccess, err := s.memberAccess(ctx, actor.TenantID, item.SpaceID, input.Username)
	if err != nil || latestAccess != access {
		item.Verification = nil
		item.Error = "Member authorization changed or could not be rechecked. Retry verification."
		s.finish(w, actor, item, runID, "verify")
		return
	}
	current, err = s.releaseUsableByMember(ctx, access, item.SpaceID, request.Candidate)
	switch {
	case err != nil || !current:
		item.Error = "Target release changed or could not be rechecked. Retry verification with the current release."
	case !repairProbeCitesExactRelease(probe, request.Candidate):
		item.Error = "Member query did not cite the exact target release."
	default:
		item.Status = "verified"
	}
	s.finish(w, actor, item, runID, "verify")
}

func (s *knowledgeRepairAPI) memberAccess(ctx context.Context, tenantID, spaceID, username string) (query.AccessContext, error) {
	user, found, err := s.users.GetByUsername(ctx, username)
	if err != nil {
		return query.AccessContext{}, err
	}
	if !found || !user.Active || user.TenantID != tenantID || (user.Role != "user" && user.Role != "readonly") {
		return query.AccessContext{}, knowledgecatalog.ErrForbidden
	}
	_, err = s.catalog.Resolve(ctx, knowledgecatalog.Principal{
		TenantID: tenantID, UserID: user.ID, Role: user.Role,
	}, spaceID, knowledgecatalog.CapabilityQuery)
	if err != nil {
		return query.AccessContext{}, err
	}
	return query.AccessContext{TenantID: tenantID, UserID: user.ID, Role: user.Role}, nil
}

func (s *knowledgeRepairAPI) releaseUsableByMember(ctx context.Context, access query.AccessContext, spaceID string,
	candidate publicationworkflow.Candidate,
) (bool, error) {
	doc, found, err := s.docs.Get(ctx, access.TenantID, candidate.DocumentID)
	if err != nil || !found {
		return false, err
	}
	if !repairDocumentVisible(doc, access.TenantID, spaceID, access.Role) ||
		doc.PublicationStatus != "published" || doc.DocStatus != "active" || doc.DeletionStatus != "active" {
		return false, nil
	}
	pair, found, err := s.releases.CurrentReleasePair(ctx, access.TenantID, candidate.DocumentID)
	return found && candidate.DocumentVersionID != "" && candidate.GenerationID != "" &&
		pair.PublishedVersionID == candidate.DocumentVersionID && pair.PublishedGenerationID == candidate.GenerationID, err
}

func repairProbeCitesExactRelease(probe knowledgerepair.Probe, candidate publicationworkflow.Candidate) bool {
	if probe.RefusalReason != "" || strings.TrimSpace(probe.Answer) == "" ||
		candidate.DocumentID == "" || candidate.DocumentVersionID == "" || candidate.GenerationID == "" {
		return false
	}
	matched := false
	for _, citation := range probe.Citations {
		if citation.DocID != candidate.DocumentID {
			continue
		}
		if citation.DocumentVersionID != candidate.DocumentVersionID || citation.GenerationID != candidate.GenerationID {
			return false
		}
		matched = true
	}
	return matched
}
