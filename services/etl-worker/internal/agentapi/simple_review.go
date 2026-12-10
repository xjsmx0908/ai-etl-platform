package agentapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"
	"unicode"

	"ai-etl-pipeline/internal/agent"
	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/indexmanifest"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/publicationworkflow"
	"ai-etl-pipeline/internal/releasecenter"
	"ai-etl-pipeline/internal/store"
)

// simpleReviewPromptVersion identifies the classification prompt, so a
// verdict can always say which prompt produced it -- the same reason the
// removed Agent-based reviewer carried reviewPromptVersion.
const simpleReviewPromptVersion = "simple-review-v1"

const simpleReviewMaxAttempts = 3

type reviewDocumentReader interface {
	Get(ctx context.Context, tenantID, docID string) (docstore.Document, bool, error)
}

type reviewChunkReader interface {
	ListChunksByDoc(ctx context.Context, tenantID, docID string, permissions []string) ([]store.StoredChunk, error)
}

type reviewSpaceReader interface {
	Space(ctx context.Context, tenantID, spaceID string) (knowledgecatalog.Space, bool, error)
}

// fitnessClassification is the one judgment this workflow needs a model for.
type fitnessClassification struct {
	SpaceFit        string `json:"space_fit"`
	KnowledgeUsable string `json:"knowledge_usable"`
	KindLabel       string `json:"kind_label"`
	usage           agent.PlanUsage
}

// FitnessClassifier classifies a document for a knowledge space within the
// remaining request and response token budget, when positive.
type FitnessClassifier interface {
	Classify(ctx context.Context, purpose, content string, remainingTokens int64) (fitnessClassification, error)
}

// SimpleReviewer runs release pre-review against an exact candidate.
type SimpleReviewer struct {
	workflow    PublicationWorkflow
	documents   reviewDocumentReader
	chunks      reviewChunkReader
	spaces      reviewSpaceReader
	classifier  FitnessClassifier
	model       string
	maxAttempts int
	tokenBudget int64
	timeout     time.Duration
}

// NewSimpleReviewer wires the deterministic reader seams and the model used
// for the one fitness judgment this workflow makes.
func NewSimpleReviewer(workflow PublicationWorkflow, documents reviewDocumentReader, chunks reviewChunkReader, classifier FitnessClassifier, model string, spaces ...reviewSpaceReader) (*SimpleReviewer, error) {
	if workflow == nil || documents == nil || chunks == nil || classifier == nil {
		return nil, fmt.Errorf("simple reviewer requires workflow, documents, chunks, and classifier")
	}
	var spaceReader reviewSpaceReader
	if len(spaces) > 0 {
		spaceReader = spaces[0]
	}
	return &SimpleReviewer{
		workflow: workflow, documents: documents, chunks: chunks, spaces: spaceReader,
		classifier: classifier, model: strings.TrimSpace(model), maxAttempts: simpleReviewMaxAttempts,
	}, nil
}

// WithClassificationLimits sets the per-review attempt and token limits.
func (r *SimpleReviewer) WithClassificationLimits(maxAttempts int, tokenBudget int64) *SimpleReviewer {
	r.maxAttempts = maxAttempts
	r.tokenBudget = tokenBudget
	return r
}

func (r *SimpleReviewer) WithTimeout(timeout time.Duration) *SimpleReviewer {
	r.timeout = timeout
	return r
}

// ReviewPublicationReport checks an exact candidate and classifies fitness
// when deterministic checks allow publication.
func (r *SimpleReviewer) ReviewPublicationReport(ctx context.Context, actor agent.Actor, documentID string) (releasecenter.AgentReview, error) {
	if r == nil {
		return releasecenter.AgentReview{}, fmt.Errorf("simple reviewer is not configured")
	}
	if r.timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, r.timeout)
		defer cancel()
	}
	documentID = strings.TrimSpace(documentID)
	workflowActor := publicationworkflow.Actor{TenantID: actor.TenantID, UserID: actor.UserID, Role: actor.Role}
	assessment, err := r.workflow.Assess(ctx, workflowActor, documentID)
	if err != nil {
		return releasecenter.AgentReview{}, err
	}
	if !assessment.Ready || assessment.Candidate == nil {
		return releasecenter.AgentReview{}, publicationworkflow.ErrNotReady
	}
	candidate := *assessment.Candidate

	document, found, err := r.documents.Get(ctx, actor.TenantID, documentID)
	if err != nil {
		return releasecenter.AgentReview{}, err
	}
	if !found {
		return releasecenter.AgentReview{}, docstore.ErrNotFound
	}

	chunks, err := loadExactCandidateChunks(ctx, r.chunks, actor.TenantID, documentID, candidate)
	if err != nil {
		return releasecenter.AgentReview{}, err
	}

	contentChunks := make([]releasecenter.ContentChunk, 0, len(chunks))
	for _, chunk := range chunks {
		contentChunks = append(contentChunks, releasecenter.ContentChunk{ChunkID: chunk.ChunkID, Content: chunk.Content})
	}
	contentReview := releasecenter.AnalyzeContent(document.Permission, contentChunks)
	if err := ctx.Err(); err != nil {
		return releasecenter.AgentReview{}, err
	}
	if contentReview.Failed || contentReview.Recommendation == "needs_info" {
		return finalizeSimpleReview(contentReview, nil, candidate, r.model), nil
	}

	space, err := lookupReviewSpace(ctx, r.spaces, actor.TenantID, document.KnowledgeSpaceID)
	if err != nil {
		return releasecenter.AgentReview{}, err
	}
	content := joinChunkContent(chunks)
	classifier := r.classifier
	classificationContent := content
	var safeChunks []store.StoredChunk
	for _, chunk := range chunks {
		if !releasecenter.ContainsSensitiveData(chunk.Content) {
			safeChunks = append(safeChunks, chunk)
		}
	}
	if len(safeChunks) != len(chunks) {
		classificationContent = joinChunkContent(safeChunks)
		if strings.TrimSpace(classificationContent) == "" {
			classifier = RuleFitnessClassifier{}
			classificationContent = content
		}
	}
	started := time.Now()
	classification, attempts, classifyErr := r.classifyWithRetry(ctx, classifier, space.Purpose, classificationContent)
	slog.InfoContext(ctx, "release fitness classification",
		"tenant_id", actor.TenantID, "document_id", documentID, "model", r.model,
		"attempts", attempts, "tokens_used", classification.usage.Total(), "token_budget", r.tokenBudget,
		"usage_estimated", classification.usage.Estimated, "duration_ms", time.Since(started).Milliseconds(),
		"failure_reason", fitnessFailureReason(classifyErr),
	)
	if err := ctx.Err(); err != nil {
		return releasecenter.AgentReview{}, err
	}
	if classifyErr != nil {
		report := finalizeSimpleReview(contentReview, nil, candidate, r.model)
		report.Status = "failed"
		report.Recommendation = "manual_review"
		report.RiskLevel = releasecenter.RiskHigh
		report.Summary = fitnessFailureReason(classifyErr)
		return report, nil
	}

	chunkIDs := chunkIDsOf(chunks)
	fitness := releasecenter.EvaluateKnowledgeFitness(releasecenter.FitnessInput{
		Purpose: space.Purpose, SpaceFit: classification.SpaceFit, KnowledgeUsable: classification.KnowledgeUsable,
		KindLabel: classification.KindLabel, EvidenceRefs: chunkIDs, ChunkIDs: chunkIDs, Content: content,
	})
	return finalizeSimpleReview(contentReview, &fitness, candidate, r.model), nil
}

func (r *SimpleReviewer) classifyWithRetry(ctx context.Context, classifier FitnessClassifier, purpose, content string) (fitnessClassification, int, error) {
	maxAttempts := r.maxAttempts
	if maxAttempts < 1 {
		maxAttempts = simpleReviewMaxAttempts
	}
	var result fitnessClassification
	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		if err := ctx.Err(); err != nil {
			return result, attempt - 1, err
		}
		used := result.usage.Total()
		if r.tokenBudget > 0 && used >= r.tokenBudget {
			return result, attempt - 1, fitnessBudgetExceeded
		}
		remaining := r.tokenBudget - used
		classification, err := classifier.Classify(ctx, purpose, content, remaining)
		if errors.Is(err, fitnessBudgetExceeded) {
			return result, attempt - 1, err
		}
		classification.usage = agent.PlanUsage{
			PromptTokens: used + min(math.MaxInt64-used, classification.usage.Total()),
			Estimated:    classification.usage.Estimated || result.usage.Estimated,
		}
		result = classification
		if r.tokenBudget > 0 {
			used := result.usage.Total()
			if used > r.tokenBudget {
				return result, attempt, fitnessBudgetExceeded
			}
		}
		if err == nil {
			return result, attempt, nil
		}
		lastErr = err
	}
	return result, maxAttempts, lastErr
}

type fitnessClassificationError string

func (err fitnessClassificationError) Error() string {
	return string(err)
}

func fitnessFailureReason(err error) string {
	var failure fitnessClassificationError
	switch {
	case err == nil:
		return ""
	case errors.As(err, &failure):
		return failure.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return "模型分类请求超时（fitness_timeout）"
	case errors.Is(err, context.Canceled):
		return "模型分类请求已取消（fitness_canceled）"
	default:
		return "模型分类服务暂不可用（fitness_unavailable）"
	}
}

// finalizeSimpleReview retains findings and the stricter result from both checks.
func finalizeSimpleReview(contentReview releasecenter.ContentReviewResult, fitness *releasecenter.FitnessResult, candidate publicationworkflow.Candidate, model string) releasecenter.AgentReview {
	findings := append([]releasecenter.Finding{}, contentReview.Findings...)
	risk := contentReview.Risk
	recommendation := contentReview.Recommendation
	if recommendation == "" {
		recommendation = "publish"
	}
	var spaceFit, knowledgeUsable, kindLabel string
	if fitness != nil {
		findings = append(findings, fitness.Findings...)
		if simpleReviewRiskRank(fitness.Risk) > simpleReviewRiskRank(risk) {
			risk = fitness.Risk
		}
		if simpleReviewRecommendationRank(fitness.Recommendation) > simpleReviewRecommendationRank(recommendation) {
			recommendation = fitness.Recommendation
		}
		spaceFit, knowledgeUsable, kindLabel = fitness.SpaceFit, fitness.KnowledgeUsable, fitness.KindLabel
	}
	if risk == "" {
		risk = releasecenter.RiskLow
	}
	report := releasecenter.AgentReview{
		Status: "completed", Recommendation: recommendation, RiskLevel: risk,
		Findings: findings, SpaceFit: spaceFit, KnowledgeUsable: knowledgeUsable, KindLabel: kindLabel,
		Candidate: &candidate, Model: model, PromptVersion: simpleReviewPromptVersion,
	}
	if contentReview.Failed {
		report.Status = "failed"
		report.Recommendation = "manual_review"
		if simpleReviewRiskRank(releasecenter.RiskHigh) > simpleReviewRiskRank(report.RiskLevel) {
			report.RiskLevel = releasecenter.RiskHigh
		}
	}
	report.Summary = contentReview.Summary
	if report.Summary == "" {
		report.Summary = "内容检查未发现问题"
	}
	releasecenter.NormalizeAgentReview(&report)
	return report
}

// loadExactCandidateChunks reads the exact version and generation in document order.
func loadExactCandidateChunks(ctx context.Context, chunkReader reviewChunkReader, tenantID, documentID string, candidate publicationworkflow.Candidate) ([]store.StoredChunk, error) {
	storedChunks, err := chunkReader.ListChunksByDoc(ctx, tenantID, documentID, nil)
	if err != nil {
		return nil, err
	}
	exactChunks := make([]store.StoredChunk, 0, len(storedChunks))
	identities := make([]indexmanifest.ChunkIdentity, 0, candidate.ExpectedChunkCount)
	seenChunkIDs := make(map[string]struct{})
	for _, chunk := range storedChunks {
		if chunk.DocumentVersionID != candidate.DocumentVersionID || chunk.GenerationID != candidate.GenerationID {
			continue
		}
		if strings.TrimSpace(chunk.ChunkID) == "" || chunk.DocID != documentID || chunk.TenantID != tenantID {
			return nil, fmt.Errorf("exact candidate contains an incomplete chunk")
		}
		if _, seen := seenChunkIDs[chunk.ChunkID]; seen {
			return nil, fmt.Errorf("exact candidate contains duplicate chunk %q", chunk.ChunkID)
		}
		seenChunkIDs[chunk.ChunkID] = struct{}{}
		exactChunks = append(exactChunks, chunk)
		identities = append(identities, indexmanifest.ChunkIdentity{
			ChunkID: chunk.ChunkID, Index: chunk.Index, ContentHash: indexmanifest.ContentHash(chunk.Content),
		})
	}
	if len(exactChunks) == 0 {
		return nil, fmt.Errorf("exact candidate content is unavailable")
	}
	if candidate.ExpectedChunkCount <= 0 || len(exactChunks) != candidate.ExpectedChunkCount {
		return nil, fmt.Errorf("exact candidate chunk count mismatch: got %d want %d", len(exactChunks), candidate.ExpectedChunkCount)
	}
	digest, err := indexmanifest.IdentityDigest(indexmanifest.GenerationIdentity{
		VersionIdentity: indexmanifest.VersionIdentity{
			TenantID: tenantID, DocumentID: candidate.DocumentID, DocumentVersionID: candidate.DocumentVersionID,
		},
		GenerationID: candidate.GenerationID,
	}, identities)
	if err != nil {
		return nil, err
	}
	if digest != candidate.ExpectedChunkDigest {
		return nil, fmt.Errorf("exact candidate chunk digest mismatch")
	}
	sort.SliceStable(exactChunks, func(i, j int) bool { return exactChunks[i].Index < exactChunks[j].Index })
	return exactChunks, nil
}

func lookupReviewSpace(ctx context.Context, spaces reviewSpaceReader, tenantID, spaceID string) (knowledgecatalog.Space, error) {
	if spaces == nil || strings.TrimSpace(spaceID) == "" {
		return knowledgecatalog.Space{}, nil
	}
	space, found, err := spaces.Space(ctx, tenantID, spaceID)
	if err != nil {
		return knowledgecatalog.Space{}, err
	}
	if !found {
		return knowledgecatalog.Space{}, nil
	}
	return space, nil
}

func joinChunkContent(chunks []store.StoredChunk) string {
	var builder strings.Builder
	for i, chunk := range chunks {
		if i > 0 {
			builder.WriteByte('\n')
		}
		builder.WriteString(chunk.Content)
	}
	return builder.String()
}

func chunkIDsOf(chunks []store.StoredChunk) []string {
	ids := make([]string, 0, len(chunks))
	for _, chunk := range chunks {
		ids = append(ids, chunk.ChunkID)
	}
	return ids
}

func simpleReviewRiskRank(risk releasecenter.RiskLevel) int {
	switch risk {
	case releasecenter.RiskCritical:
		return 4
	case releasecenter.RiskHigh:
		return 3
	case releasecenter.RiskMedium:
		return 2
	case releasecenter.RiskLow:
		return 1
	default:
		return 0
	}
}

func simpleReviewRecommendationRank(recommendation string) int {
	switch strings.ToLower(strings.TrimSpace(recommendation)) {
	case "manual_review", "reject":
		return 3
	case "needs_info":
		return 2
	case "publish":
		return 1
	default:
		return 0
	}
}

const (
	maxFitnessContentRunes = 6000
	maxFitnessResponse     = 1 << 20
	invalidFitnessResponse = fitnessClassificationError("模型分类响应不符合预期（fitness_response_invalid）")
	fitnessBudgetExceeded  = fitnessClassificationError("模型分类超出预审 token 预算（token_budget_exceeded）")
)

const fitnessClassifierSystemPrompt = `你只做一件事：判断给定的文档内容，是否适合作为正式知识发布到指定的知识空间。
不要输出 <think> 标签、分析过程或 markdown，只返回一个 JSON 对象，格式为：
{"space_fit":"match|mismatch|uncertain","knowledge_usable":"usable|not_knowledge|incomplete","kind_label":"给人看的中文备注，最多20字，可省略"}
space_fit：如果没有给出知识空间用途，固定回答 match。
knowledge_usable：聊天记录、占位稿、与正文无关的闲聊判为 not_knowledge；内容明显残缺、读不出完整结论判为 incomplete；否则 usable。
kind_label 是给人看的中文备注，不是发布开关，绝不能写到文档上。`

// LLMFitnessClassifier validates one chat-completions result per call.
type LLMFitnessClassifier struct {
	endpoint  string
	apiKey    string
	model     string
	maxTokens int
	client    *http.Client
}

// LLMFitnessClassifierOptions configures LLMFitnessClassifier.
type LLMFitnessClassifierOptions struct {
	Endpoint  string
	APIKey    string
	Model     string
	MaxTokens int
	Timeout   time.Duration
	Client    *http.Client
}

// NewLLMFitnessClassifier builds the production classifier.
func NewLLMFitnessClassifier(opts LLMFitnessClassifierOptions) (*LLMFitnessClassifier, error) {
	endpoint := normalizeChatCompletionsEndpoint(opts.Endpoint)
	if endpoint == "" {
		return nil, fmt.Errorf("fitness classifier endpoint is required")
	}
	model := strings.TrimSpace(opts.Model)
	if model == "" {
		return nil, fmt.Errorf("fitness classifier model is required")
	}
	maxTokens := opts.MaxTokens
	if maxTokens <= 0 {
		maxTokens = 300
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 20 * time.Second
	}
	client := opts.Client
	if client == nil {
		client = &http.Client{Timeout: timeout}
	}
	return &LLMFitnessClassifier{endpoint: endpoint, apiKey: opts.APIKey, model: model, maxTokens: maxTokens, client: client}, nil
}

// Classify makes exactly one chat-completions call and parses its JSON
// output. A malformed or empty response is an error for the caller to retry;
// it is never papered over with a guessed default here.
func (c *LLMFitnessClassifier) Classify(ctx context.Context, purpose, content string, remainingTokens int64) (fitnessClassification, error) {
	if c == nil {
		return fitnessClassification{}, fmt.Errorf("fitness classifier is not configured")
	}
	if err := ctx.Err(); err != nil {
		return fitnessClassification{}, err
	}
	request := chatCompletionRequest{
		Model: c.model, Temperature: 0, MaxTokens: c.maxTokens,
		ResponseFormat: map[string]string{"type": "json_object"},
		Messages: []chatMessage{
			{Role: "system", Content: fitnessClassifierSystemPrompt},
			{Role: "user", Content: fitnessUserPrompt(purpose, content)},
		},
	}
	body, err := json.Marshal(request)
	if err != nil {
		return fitnessClassification{}, fmt.Errorf("marshal fitness classifier request: %w", err)
	}
	if remainingTokens > 0 {
		completionBudget := remainingTokens - estimatedPlannerUsage(len(body), 0).PromptTokens
		if completionBudget <= 0 {
			return fitnessClassification{}, fitnessBudgetExceeded
		}
		if completionBudget < int64(request.MaxTokens) {
			request.MaxTokens = int(completionBudget)
			body, err = json.Marshal(request)
			if err != nil {
				return fitnessClassification{}, fmt.Errorf("marshal fitness classifier request: %w", err)
			}
		}
	}
	estimatedUsage := estimatedPlannerUsage(len(body), request.MaxTokens)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return fitnessClassification{}, fmt.Errorf("create fitness classifier request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if c.apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+c.apiKey)
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return fitnessClassification{usage: estimatedUsage}, fmt.Errorf("fitness classifier request failed: %w", err)
	}
	defer resp.Body.Close()
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, maxFitnessResponse+1))
	var chatResp chatCompletionResponse
	decodeErr := json.Unmarshal(respBody, &chatResp)
	result := fitnessClassification{usage: estimatedUsage}
	if decodeErr == nil && chatResp.Usage.PromptTokens >= 0 && chatResp.Usage.CompletionTokens >= 0 {
		prompt := chatResp.Usage.PromptTokens
		completion := min(chatResp.Usage.CompletionTokens, math.MaxInt64-prompt)
		if total := max(chatResp.Usage.TotalTokens, prompt+completion); total > 0 {
			result.usage = agent.PlanUsage{PromptTokens: total}
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return result, fitnessClassificationError(fmt.Sprintf("模型分类服务返回 HTTP %d（fitness_http_error）", resp.StatusCode))
	}
	if readErr != nil {
		return result, fmt.Errorf("read fitness classifier response: %w", readErr)
	}
	if len(respBody) > maxFitnessResponse || decodeErr != nil || len(chatResp.Choices) == 0 {
		return result, invalidFitnessResponse
	}
	parsed, err := decodeFitnessClassification(chatResp.Choices[0].Message.Content)
	parsed.usage = result.usage
	return parsed, err
}

func decodeFitnessClassification(content string) (fitnessClassification, error) {
	content = strings.TrimSpace(content)
	if strings.HasPrefix(content, "<think>") {
		_, remaining, ok := strings.Cut(content, "</think>")
		if !ok {
			return fitnessClassification{}, invalidFitnessResponse
		}
		content = strings.TrimSpace(remaining)
	}
	if fenced, ok := strings.CutPrefix(content, "```"); ok {
		fenced, ok = strings.CutSuffix(fenced, "```")
		if !ok {
			return fitnessClassification{}, invalidFitnessResponse
		}
		fenced = strings.TrimPrefix(strings.TrimPrefix(fenced, "json"), "JSON")
		content = strings.TrimSpace(fenced)
	}

	var parsed fitnessClassification
	if err := json.Unmarshal([]byte(content), &parsed); err != nil {
		return fitnessClassification{}, invalidFitnessResponse
	}
	switch parsed.SpaceFit {
	case releasecenter.SpaceFitMatch, releasecenter.SpaceFitMismatch, releasecenter.SpaceFitUncertain:
	default:
		return fitnessClassification{}, invalidFitnessResponse
	}
	switch parsed.KnowledgeUsable {
	case releasecenter.KnowledgeUseUsable, releasecenter.KnowledgeUseNotKnowledge, releasecenter.KnowledgeUseIncomplete:
	default:
		return fitnessClassification{}, invalidFitnessResponse
	}
	return parsed, nil
}

func fitnessUserPrompt(purpose, content string) string {
	runes := []rune(content)
	if len(runes) > maxFitnessContentRunes {
		content = string(runes[:maxFitnessContentRunes])
	}
	purpose = strings.TrimSpace(purpose)
	if purpose == "" {
		purpose = "(未设置)"
	}
	return fmt.Sprintf("知识空间用途：%s\n\n文档内容：\n%s", purpose, content)
}

// RuleFitnessClassifier classifies with local knowledge-space keyword checks.
type RuleFitnessClassifier struct{}

func (RuleFitnessClassifier) Classify(_ context.Context, purpose, content string, _ int64) (fitnessClassification, error) {
	result := fitnessClassification{KnowledgeUsable: releasecenter.KnowledgeUseUsable}
	if strings.TrimSpace(purpose) != "" {
		result.SpaceFit = releasecenter.SpaceFitMismatch
		if knowledgeSpaceOverlaps(purpose, content) {
			result.SpaceFit = releasecenter.SpaceFitMatch
		}
	}
	return result, nil
}

func knowledgeSpaceOverlaps(purpose, content string) bool {
	letters := make([]rune, 0, len(purpose))
	for _, letter := range strings.ToLower(purpose) {
		if unicode.IsLetter(letter) && !strings.ContainsRune("的和或及与只放已不把为在是了等并将对中存进用可作当这个本该其", letter) {
			letters = append(letters, letter)
		}
	}
	if len(letters) < 2 {
		return len(letters) == 1 && strings.Contains(strings.ToLower(content), string(letters))
	}
	lowered := strings.ToLower(content)
	tokens := make(map[string]struct{}, len(letters)-1)
	hits := 0
	for index := 1; index < len(letters); index++ {
		token := string(letters[index-1 : index+1])
		if _, seen := tokens[token]; seen {
			continue
		}
		tokens[token] = struct{}{}
		if strings.Contains(lowered, token) {
			hits++
		}
	}
	return hits > 0 && hits >= min(2, len(tokens))
}
