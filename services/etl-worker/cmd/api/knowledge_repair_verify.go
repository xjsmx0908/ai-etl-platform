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
	"ai-etl-pipeline/internal/userstore"
	"github.com/google/uuid"
)

func (s *knowledgeRepairAPI) verify(w http.ResponseWriter, r *http.Request, actor auth.Principal, item knowledgerepair.Case) {
	var input struct {
		TriageID       string `json:"triage_id"`
		Username       string `json:"username"`
		ExpectedAnswer string `json:"expected_answer"`
	}
	if !decodeJSONBody(w, r, &input, defaultJSONBodyBytes, "invalid repair verification") {
		return
	}
	input.Username = strings.TrimSpace(input.Username)
	input.ExpectedAnswer = strings.TrimSpace(input.ExpectedAnswer)
	if _, err := uuid.Parse(input.TriageID); err != nil || len(input.Username) > 128 || utf8.RuneCountInString(input.ExpectedAnswer) > 2000 ||
		(input.ExpectedAnswer == "" && item.ExpectedAnswer == "") {
		writeError(w, http.StatusBadRequest, "triage ID and expected answer are required")
		return
	}
	if item.Status == "closed" || item.Triage == nil || item.Triage.ID != input.TriageID ||
		(item.Triage.Action != knowledgerepair.ActionPublication && item.Triage.Action != knowledgerepair.ActionRetrieval) {
		writeError(w, http.StatusConflict, "choose a publication or retrieval action before verification")
		return
	}
	if (item.FeedbackOrigin == nil) == (input.Username == "") {
		writeError(w, http.StatusBadRequest, "a member username is required only for administrator-created cases")
		return
	}
	if !s.admit(w) {
		return
	}
	defer func() { <-s.operation }()
	ctx, cancel := context.WithTimeout(r.Context(), repairTimeout)
	defer cancel()
	access, err := s.verificationAccess(ctx, actor.TenantID, item, input.Username)
	if errors.Is(err, knowledgecatalog.ErrForbidden) || errors.Is(err, knowledgecatalog.ErrNotFound) {
		writeError(w, http.StatusForbidden, "the original requester or selected member no longer has the required query access")
		return
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "could not check space membership")
		return
	}
	var request releasecenter.ReleaseRequest
	if item.Triage.Action == knowledgerepair.ActionPublication {
		var ok bool
		request, ok = s.repairVerificationRequest(w, ctx, access, item)
		if !ok {
			return
		}
	}

	runID := uuid.NewString()
	item, err = s.store.Begin(ctx, actor.TenantID, item.ID, runID, "verifying", input.ExpectedAnswer, input.TriageID)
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
		ReleaseRequestID: request.ID, Username: input.Username, Subject: access.UserID, Role: access.Role, DocumentID: request.Candidate.DocumentID,
		DocumentVersionID: request.Candidate.DocumentVersionID, GenerationID: request.Candidate.GenerationID,
		Probe: probe, VerifiedAt: time.Now().UTC(),
	}
	latestAccess, err := s.verificationAccess(ctx, actor.TenantID, item, input.Username)
	if err != nil || latestAccess != access {
		item.Verification = nil
		item.Error = "Member authorization changed or could not be rechecked. Retry verification."
		s.finish(w, actor, item, runID, "verify")
		return
	}
	current, err := s.repairProbeSourcesCurrent(ctx, access, item.SpaceID, probe)
	switch {
	case err != nil || !current:
		item.Verification = nil
		item.Error = "An answer source changed or is no longer visible. Retry verification."
	case probe.RefusalReason != "" || strings.TrimSpace(probe.Answer) == "" || len(probe.Citations) == 0:
		item.Error = "The query did not return an answer with current citations."
	case request.ID != "" && !repairProbeCitesExactRelease(probe, request.Candidate):
		item.Error = "Member query did not cite the exact target release."
	default:
		item.Status = "verified"
	}
	s.finish(w, actor, item, runID, "verify")
}

func (s *knowledgeRepairAPI) verificationAccess(ctx context.Context, tenantID string, item knowledgerepair.Case, username string) (query.AccessContext, error) {
	var user userstore.User
	var found bool
	var err error
	origin := item.FeedbackOrigin
	if origin == nil {
		user, found, err = s.users.GetByUsername(ctx, username)
	} else {
		user, found, err = s.users.GetByID(ctx, origin.Subject)
	}
	if err != nil {
		return query.AccessContext{}, err
	}
	if !found || !user.Active || user.TenantID != tenantID ||
		(origin != nil && user.Role != origin.Role) || (origin == nil && user.Role == "admin") {
		return query.AccessContext{}, knowledgecatalog.ErrForbidden
	}
	_, err = s.catalog.Resolve(ctx, knowledgecatalog.Principal{
		TenantID: tenantID, UserID: user.ID, Role: user.Role,
	}, item.SpaceID, knowledgecatalog.CapabilityQuery)
	if err != nil {
		return query.AccessContext{}, err
	}
	return query.AccessContext{TenantID: tenantID, UserID: user.ID, Role: user.Role}, nil
}

func (s *knowledgeRepairAPI) repairVerificationRequest(w http.ResponseWriter, ctx context.Context, access query.AccessContext, item knowledgerepair.Case) (releasecenter.ReleaseRequest, bool) {
	if item.Triage.ReleaseRequestID == "" {
		writeError(w, http.StatusConflict, "link a release request before verification")
		return releasecenter.ReleaseRequest{}, false
	}
	request, err := s.requests.GetRequest(ctx, access.TenantID, item.Triage.ReleaseRequestID)
	if errors.Is(err, releasecenter.ErrRequestNotFound) {
		writeError(w, http.StatusNotFound, "linked release request not found")
		return releasecenter.ReleaseRequest{}, false
	}
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "release request unavailable")
		return releasecenter.ReleaseRequest{}, false
	}
	if request.State != releasecenter.RequestPublished {
		writeError(w, http.StatusConflict, "linked release request must be published")
		return releasecenter.ReleaseRequest{}, false
	}
	current, err := s.releaseUsableByMember(ctx, access, item.SpaceID, request.Candidate)
	if err != nil {
		writeError(w, http.StatusServiceUnavailable, "release version unavailable")
		return releasecenter.ReleaseRequest{}, false
	}
	if !current {
		writeError(w, http.StatusConflict, "linked release must be current and visible to the requester in this space")
		return releasecenter.ReleaseRequest{}, false
	}
	return request, true
}

func (s *knowledgeRepairAPI) repairProbeSourcesCurrent(ctx context.Context, access query.AccessContext, spaceID string, probe knowledgerepair.Probe) (bool, error) {
	for _, citation := range probe.Citations {
		candidate := publicationworkflow.Candidate{
			DocumentID: citation.DocID, DocumentVersionID: citation.DocumentVersionID, GenerationID: citation.GenerationID,
		}
		current, err := s.releaseUsableByMember(ctx, access, spaceID, candidate)
		if err != nil || !current {
			return current, err
		}
	}
	return true, nil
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
