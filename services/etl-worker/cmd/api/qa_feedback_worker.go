package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/knowledgerepair"
	"ai-etl-pipeline/internal/publicationworkflow"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/releasecenter"
	"github.com/google/uuid"
)

const (
	feedbackLease    = 2 * time.Minute
	feedbackTimeout  = 75 * time.Second
	feedbackAttempts = 2
)

type feedbackEvidence struct {
	ID   string `json:"evidence_id"`
	Text string `json:"text"`
}

type feedbackDecision struct {
	Disposition   string `json:"disposition"`
	FollowUpQuery string `json:"follow_up_query"`
	Citations     []struct {
		ID    string `json:"evidence_id"`
		Quote string `json:"quote"`
	} `json:"citations"`
}

func (service *answerFeedbackAPI) purgeExpired(ctx context.Context) {
	tick := time.NewTicker(time.Minute)
	defer tick.Stop()
	for ctx.Err() == nil {
		purgeCtx, cancel := context.WithTimeout(ctx, 4*time.Second)
		_, err := service.store.PurgeExpired(purgeCtx, 1000)
		cancel()
		if err != nil && ctx.Err() == nil {
			slog.Warn("could not purge expired answer feedback")
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (service *answerFeedbackAPI) run(ctx context.Context) {
	poll := time.NewTicker(2 * time.Second)
	defer poll.Stop()
	for ctx.Err() == nil {
		if service.runNext(ctx) {
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-poll.C:
		case <-service.wake:
		}
	}
}

func (service *answerFeedbackAPI) runNext(ctx context.Context) bool {
	claimCtx, cancelClaim := context.WithTimeout(ctx, 4*time.Second)
	item, err := service.store.Claim(claimCtx, feedbackLease, feedbackAttempts)
	cancelClaim()
	if err != nil {
		if !errors.Is(err, knowledgerepair.ErrNotFound) && ctx.Err() == nil {
			slog.Warn("answer feedback claim failed")
		}
		return false
	}

	inspectCtx, cancelInspect := context.WithTimeout(ctx, feedbackTimeout)
	result, repair, err := service.inspect(inspectCtx, item)
	cancelInspect()
	if ctx.Err() != nil {
		return false
	}
	writeCtx, cancelWrite := context.WithTimeout(ctx, 4*time.Second)
	defer cancelWrite()
	if err != nil {
		slog.Warn("answer feedback diagnosis failed", "answer_id", item.Snapshot.ID, "attempt", item.Attempts)
		if item.Attempts < feedbackAttempts {
			if retryErr := service.store.Retry(writeCtx, item, feedbackAttempts); retryErr != nil {
				slog.Warn("could not reschedule answer feedback", "answer_id", item.Snapshot.ID)
			}
			return true
		}
		if finishErr := service.store.Complete(writeCtx, item, knowledgerepair.FeedbackFailed, nil, nil); finishErr != nil {
			slog.Warn("could not persist failed answer feedback", "answer_id", item.Snapshot.ID)
		}
		return true
	}
	payload, err := json.Marshal(result)
	if err == nil {
		err = service.store.Complete(writeCtx, item, knowledgerepair.FeedbackCompleted, payload, repair)
	}
	if err != nil {
		slog.Warn("could not persist answer feedback result", "answer_id", item.Snapshot.ID)
	}
	return true
}

func (service *answerFeedbackAPI) inspect(ctx context.Context, item knowledgerepair.Feedback) (feedbackResult, *knowledgerepair.Case, error) {
	snapshot := item.Snapshot
	access, err := service.currentAccess(ctx, snapshot)
	if errors.Is(err, knowledgecatalog.ErrForbidden) || errors.Is(err, knowledgecatalog.ErrNotFound) {
		return feedbackResult{Status: "needs_review"}, nil, nil
	}
	if err != nil {
		return feedbackResult{}, nil, err
	}
	var original feedbackOriginal
	var originalSources []feedbackSource
	var originalAccess feedbackAccess
	for _, field := range []struct {
		raw    json.RawMessage
		target any
	}{{snapshot.Answer, &original}, {snapshot.Citations, &originalSources}, {snapshot.Authorization, &originalAccess}} {
		if err := json.Unmarshal(field.raw, field.target); err != nil {
			return feedbackResult{}, nil, err
		}
	}
	request := query.Request{Question: snapshot.Question, TopK: 5, KnowledgeSpaceID: snapshot.SpaceID, ApplicableScope: originalAccess.ApplicableScope}
	evidence := make([]feedbackEvidence, 0, 2*request.TopK)
	sources := make(map[string]feedbackSource, 2*request.TopK)
	var decision feedbackDecision
	for remaining := 1; remaining >= 0; remaining-- {
		for _, source := range originalSources {
			visible, err := service.currentSource(ctx, access, snapshot.SpaceID, source)
			if err != nil {
				return feedbackResult{}, nil, err
			}
			if !visible {
				return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, "原回答所用资料已无法核对当前发布版本，请重新核对。", nil, nil), nil
			}
		}
		before := len(evidence)
		var conflict bool
		evidence, conflict, err = service.collectFeedbackEvidence(ctx, request, access, evidence, sources)
		if err != nil {
			return feedbackResult{}, nil, err
		}
		if conflict {
			return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, "当前已发布资料存在冲突，请核对适用范围和权威来源。", evidence, sources), nil
		}
		if remaining == 0 && len(evidence) == before {
			break
		}
		decision, err = service.diagnoseFeedback(ctx, item, original, evidence, remaining)
		if err != nil {
			return feedbackResult{}, nil, err
		}
		if decision.FollowUpQuery == "" {
			break
		}
		request.Question = decision.FollowUpQuery
		access, err = service.currentAccess(ctx, snapshot)
		if errors.Is(err, knowledgecatalog.ErrForbidden) || errors.Is(err, knowledgecatalog.ErrNotFound) {
			return feedbackResult{Status: "needs_review"}, nil, nil
		}
		if err != nil {
			return feedbackResult{}, nil, err
		}
		for _, source := range sources {
			visible, err := service.currentSource(ctx, access, snapshot.SpaceID, source)
			if err != nil {
				return feedbackResult{}, nil, err
			}
			if !visible {
				return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, "诊断期间资料访问范围发生变化，请核对当前发布版本。", nil, nil), nil
			}
		}
	}
	access, err = service.currentAccess(ctx, snapshot)
	if errors.Is(err, knowledgecatalog.ErrForbidden) || errors.Is(err, knowledgecatalog.ErrNotFound) {
		return feedbackResult{Status: "needs_review"}, nil, nil
	}
	if err != nil {
		return feedbackResult{}, nil, err
	}
	for _, source := range originalSources {
		visible, err := service.currentSource(ctx, access, snapshot.SpaceID, source)
		if err != nil {
			return feedbackResult{}, nil, err
		}
		if !visible {
			return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, "诊断期间原回答所用资料发生变化，请核对当前发布版本。", nil, nil), nil
		}
	}
	for _, source := range sources {
		visible, err := service.currentSource(ctx, access, snapshot.SpaceID, source)
		if err != nil {
			return feedbackResult{}, nil, err
		}
		if !visible {
			return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, "诊断期间资料访问范围发生变化，请核对当前发布版本。", nil, nil), nil
		}
	}
	if decision.Disposition == "needs_review" {
		summary := "当前资料无法确认回答，请核查适用范围与权威来源。"
		if len(evidence) == 0 {
			summary = "未找到当前可核对的已发布资料，请检查是否缺少权威来源。"
		}
		return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, summary, evidence, sources), nil
	}
	correction := verifyFeedbackQuotes(decision, sources)
	if correction == nil || (decision.Disposition == "confirms" && original.RefusalReason != "") {
		return feedbackResult{Status: "needs_review"}, feedbackRepairCase(item, "无法确认核查结论，请核对引文与原问题。", evidence, sources), nil
	}
	status := "corrected"
	if decision.Disposition == "confirms" {
		status = "confirmed"
	}
	return feedbackResult{Status: status, Correction: correction}, nil, nil
}

func (service *answerFeedbackAPI) collectFeedbackEvidence(ctx context.Context, request query.Request, access query.AccessContext, evidence []feedbackEvidence, sources map[string]feedbackSource) ([]feedbackEvidence, bool, error) {
	response, err := service.queries.FeedbackEvidence(ctx, request, access)
	if err != nil {
		return nil, false, err
	}
	key := func(source feedbackSource) [4]string {
		return [4]string{source.DocID, source.ChunkID, source.Version, source.Generation}
	}
	seen := make(map[[4]string]bool, len(sources)+request.TopK)
	for _, source := range sources {
		seen[key(source)] = true
	}
	limit := len(evidence) + request.TopK
	for _, source := range response.RetrievedSources {
		if len(evidence) >= limit {
			break
		}
		if releasecenter.ContainsSensitiveData(source.Content) {
			continue
		}
		source.Content = strings.TrimSpace(repairExcerpt(source.Content, 2500))
		bound := feedbackSource{SourceContext: source, Version: source.DocumentVersionID, Generation: source.GenerationID}
		if source.Content == "" || seen[key(bound)] {
			continue
		}
		visible, err := service.currentSource(ctx, access, request.KnowledgeSpaceID, bound)
		if err != nil {
			return nil, false, err
		}
		if visible {
			id := uuid.NewString()
			evidence = append(evidence, feedbackEvidence{ID: id, Text: source.Content})
			sources[id] = bound
			seen[key(bound)] = true
		}
	}
	return evidence, response.Retrieval != nil && response.Retrieval.ConflictDetected, nil
}

func (service *answerFeedbackAPI) currentSource(ctx context.Context, access query.AccessContext, space string, source feedbackSource) (bool, error) {
	return service.repairs.releaseUsableByMember(ctx, access, space, publicationworkflow.Candidate{
		DocumentID: source.DocID, DocumentVersionID: source.Version, GenerationID: source.Generation,
	})
}

func (service *answerFeedbackAPI) diagnoseFeedback(ctx context.Context, item knowledgerepair.Feedback, original feedbackOriginal, evidence []feedbackEvidence, remainingSearches int) (feedbackDecision, error) {
	input, err := json.Marshal(struct {
		Question          string             `json:"question"`
		Report            string             `json:"report"`
		OriginalAnswer    string             `json:"original_answer"`
		Evidence          []feedbackEvidence `json:"evidence"`
		RemainingSearches int                `json:"remaining_searches"`
	}{item.Snapshot.Question, item.Comment, original.Text, evidence, remainingSearches})
	if err != nil {
		return feedbackDecision{}, err
	}
	if len(input) > 64<<10 {
		return feedbackDecision{Disposition: "needs_review"}, nil
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, service.repairs.agentURL+"/v1/diagnose-feedback", bytes.NewReader(input))
	if err != nil {
		return feedbackDecision{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-Internal-Token", service.repairs.agentToken)
	resp, err := service.repairs.client.Do(req)
	if err != nil {
		return feedbackDecision{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return feedbackDecision{}, errors.New("feedback agent returned an unsuccessful status")
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		return feedbackDecision{}, err
	}
	var result feedbackDecision
	if err := json.Unmarshal(body, &result); err != nil {
		return feedbackDecision{}, err
	}
	if result.FollowUpQuery != "" {
		term := strings.TrimSpace(result.FollowUpQuery)
		if remainingSearches == 0 || result.Disposition != "needs_review" || len(result.Citations) != 0 ||
			term == "" || utf8.RuneCountInString(term) > 300 || strings.EqualFold(term, strings.TrimSpace(item.Snapshot.Question)) ||
			releasecenter.ContainsSensitiveData(term) {
			return feedbackDecision{}, errors.New("invalid feedback follow-up search")
		}
		result.FollowUpQuery = term
	}
	switch result.Disposition {
	case "confirms", "corrects", "needs_review":
		return result, nil
	default:
		return feedbackDecision{}, errors.New("unknown feedback diagnosis disposition")
	}
}

func verifyFeedbackQuotes(decision feedbackDecision, sources map[string]feedbackSource) *feedbackCorrection {
	if len(decision.Citations) == 0 || len(decision.Citations) > 5 {
		return nil
	}
	quotes := make([]string, 0, len(decision.Citations))
	citations := make([]feedbackSource, 0, len(decision.Citations))
	for _, citation := range decision.Citations {
		source, found := sources[citation.ID]
		if !found || strings.TrimSpace(citation.Quote) == "" ||
			!strings.Contains(source.Content, citation.Quote) || releasecenter.ContainsSensitiveData(citation.Quote) {
			return nil
		}
		source.Content = citation.Quote
		citations = append(citations, source)
		quotes = append(quotes, citation.Quote)
	}
	return &feedbackCorrection{Answer: strings.Join(quotes, "\n\n"), Citations: citations}
}

func feedbackRepairCase(item knowledgerepair.Feedback, summary string, evidence []feedbackEvidence, sources map[string]feedbackSource) *knowledgerepair.Case {
	if item.Snapshot.SpaceID == "user-uploads" {
		return nil
	}
	evidenceID := uuid.NewString()
	repair := &knowledgerepair.Case{
		ID: uuid.NewString(), SpaceID: item.Snapshot.SpaceID, Question: item.Snapshot.Question, Status: "diagnosed",
		Diagnosis: &knowledgerepair.Diagnosis{
			Disposition: "inconclusive", Summary: summary,
			Recommendation: "核对资料责任人和现行版本。需要修订正式知识时，走知识发布审批。",
			EvidenceIDs:    []string{evidenceID},
		},
		Evidence: []knowledgerepair.Evidence{{ID: evidenceID, Name: "feedback", Data: json.RawMessage(`{"source":"answer_feedback"}`)}},
	}
	if len(evidence) > 0 {
		hits := make([]feedbackSource, 0, len(evidence))
		for _, row := range evidence {
			source := sources[row.ID]
			source.Content = ""
			hits = append(hits, source)
		}
		raw, _ := json.Marshal(map[string]any{"hits": hits})
		searchID := uuid.NewString()
		repair.Diagnosis.EvidenceIDs = append(repair.Diagnosis.EvidenceIDs, searchID)
		repair.Evidence = append(repair.Evidence, knowledgerepair.Evidence{ID: searchID, Name: "search", Data: raw})
	}
	return repair
}
