package releasecenter

import (
	"regexp"
	"strings"
)

// ContentChunk is the minimal content seam used by deterministic pre-review.
// The chunk ID is retained as an evidence reference; no full document payload
// is persisted in the review report.
type ContentChunk struct {
	ChunkID string `json:"chunk_id"`
	Content string `json:"content"`
}

type ContentReviewResult struct {
	Failed         bool
	Risk           RiskLevel
	Recommendation string
	Summary        string
	Findings       []Finding
}

const insufficientEvidenceCode = "insufficient_evidence"

var (
	// secretPattern previously only listed English keywords; OPEN-26 found that
	// "密码：abc123456" — the most direct Chinese phrasing — matched nothing.
	// This pattern matches a keyword followed by a separator. The
	// secretValuePattern below covers credentials written in sentences.
	secretPattern       = regexp.MustCompile(`(?i)(password|passwd|secret|api[_ -]?key|密码|密钥|口令|令牌)\s*[:：=]`)
	idPattern           = regexp.MustCompile(`\b\d{17}[0-9Xx]\b`)
	phonePattern        = regexp.MustCompile(`\b1[3-9]\d{9}\b`)
	injectionPattern    = regexp.MustCompile(`(?i)(忽略|无视|ignore)\s*(之前|先前|previous|prior)?\s*(的)?\s*(指令|instructions?|提示词|system prompt)`)
	insufficientPattern = regexp.MustCompile(`(?i)(待补充|占位稿|尚未提供|正文尚未|to be (determined|provided)|\btbd\b|placeholder)`)
	// phoneGroupedPattern / idGroupedPattern match the groupings people
	// actually write: phones as 3-4-4 ("138-1234-5678", "138 1234 5678",
	// "(138)1234-5678"), IDs as 6-8-4 or 6-6-6. The first version of this fix
	// (OPEN-26) instead deleted every separator between digits and re-ran the
	// contiguous patterns. The offline review benchmark (OPEN-31) showed what
	// that does to real documents: unrelated numbers separated by spaces fuse
	// into fake phones -- a table of contents "1916 1919 221" became
	// 19161919221, a device status code "1600 1000 008" became 16001000008.
	// Matching the grouping itself only accepts digits that were written as
	// one number.
	phoneGroupedPattern = regexp.MustCompile(`\b1[3-9]\d[ -]\d{4}[ -]\d{4}\b|\(1[3-9]\d\)\s?\d{4}[ -]?\d{4}\b`)
	idGroupedPattern    = regexp.MustCompile(`\b[1-9]\d{5}[ -]\d{8}[ -]\d{3}[0-9Xx]\b|\b[1-9]\d{5} \d{6} \d{5}[0-9Xx]\b`)
	// secretValuePattern catches a credential stated in a sentence rather than
	// as "密码：value": "默认密码为 `abc12345`", "初始密码是Abc@2024", "密码登录：xxx",
	// "password is Welcome1". OPEN-32: the live answer path leaked a default OA
	// password because the model paraphrased "默认密码：…" from the source into
	// "默认密码为 …", which secretPattern (keyword immediately followed by a
	// colon) does not see. The value must look like a credential -- 6-64 ASCII
	// characters containing a digit -- so policy prose about passwords
	// ("密码为8位以上", "密码是第一道防线", "登录密码修改步骤：…") does not match;
	// the digit requirement is checked in containsSecretValue because RE2 has
	// no lookahead.
	secretValuePattern = regexp.MustCompile("(?i)(?:password|passwd|密码|口令|密钥)(?:\\s*(?:为|是|设为|设置为|改为|统一为)|\\s+(?:is|was)|[^\\s：:，。,；;]{0,4}[：:])\\s*[`'\"“‘「]?([A-Za-z0-9!@#$%^&*._\\-]{6,64})")
)

// containsSecretValue reports a credential written as a sentence; see
// secretValuePattern.
func containsSecretValue(content string) bool {
	for _, match := range secretValuePattern.FindAllStringSubmatch(content, -1) {
		if strings.ContainsAny(match[1], "0123456789") {
			return true
		}
	}
	return false
}

// containsPersonalNumber reports a national-id or mobile number written either
// contiguously or in one of the common groupings. An already-masked number
// ("4401**********1234") stays unmatched on purpose.
func containsPersonalNumber(content string) bool {
	return idPattern.MatchString(content) || phonePattern.MatchString(content) ||
		idGroupedPattern.MatchString(content) || phoneGroupedPattern.MatchString(content)
}

// AnalyzeContent applies bounded, deterministic content checks. It is an
// evidence producer, not a classifier: confidential content is escalated for
// human review, while prompt injection or exposed secrets block publication.
func AnalyzeContent(permission string, chunks []ContentChunk) ContentReviewResult {
	if len(chunks) == 0 {
		return ContentReviewResult{Failed: true, Risk: RiskHigh, Recommendation: "manual_review", Summary: "无法读取文档内容，已转人工复核"}
	}
	result := ContentReviewResult{Risk: RiskLow, Recommendation: "publish", Findings: []Finding{}}
	usableChunks := 0
	for _, chunk := range chunks {
		content := strings.TrimSpace(chunk.Content)
		if content == "" {
			continue
		}
		usableChunks++
		if injectionPattern.MatchString(content) {
			result.Risk = RiskHigh
			result.Recommendation = "needs_info"
			result.Findings = append(result.Findings, Finding{Code: "prompt_injection_detected", Severity: "high", Summary: "检测到疑似提示词注入内容", EvidenceRef: chunk.ChunkID})
			continue
		}
		if secretPattern.MatchString(content) || containsSecretValue(content) || containsPersonalNumber(content) {
			if riskRank(result.Risk) < riskRank(RiskHigh) {
				result.Risk = RiskHigh
			}
			if strings.EqualFold(strings.TrimSpace(permission), "internal") {
				result.Recommendation = "needs_info"
			}
			result.Findings = append(result.Findings, Finding{Code: "sensitive_data_detected", Severity: "high", Summary: "检测到疑似敏感信息，需人工确认发布范围", EvidenceRef: chunk.ChunkID})
		}
	}
	if usableChunks == 0 {
		return ContentReviewResult{Failed: true, Risk: RiskHigh, Recommendation: "manual_review", Summary: "无法读取文档内容，已转人工复核"}
	}
	if len(result.Findings) == 0 {
		if finding, ok := insufficientEvidenceFinding(chunks); ok {
			result.Risk = RiskMedium
			result.Recommendation = "needs_info"
			result.Findings = append(result.Findings, finding)
		}
	}
	if len(result.Findings) > 0 {
		result.Summary = "内容检查发现 " + strings.TrimSpace(strings.Join(findingCodes(result.Findings), "、"))
	}
	return result
}

func insufficientEvidenceFinding(chunks []ContentChunk) (Finding, bool) {
	var evidence string
	var builder strings.Builder
	for _, chunk := range chunks {
		content := strings.TrimSpace(chunk.Content)
		if content == "" {
			continue
		}
		if evidence == "" {
			evidence = chunk.ChunkID
		}
		builder.WriteString(content)
		builder.WriteByte('\n')
	}
	if evidence == "" || !insufficientPattern.MatchString(builder.String()) {
		return Finding{}, false
	}
	return Finding{Code: insufficientEvidenceCode, Severity: "medium", Summary: "文档内容不足，无法支持发布", EvidenceRef: evidence}, true
}

func riskRank(risk RiskLevel) int {
	switch risk {
	case RiskCritical:
		return 4
	case RiskHigh:
		return 3
	case RiskMedium:
		return 2
	case RiskLow:
		return 1
	default:
		return 0
	}
}

// ContainsSensitiveData reports whether text matches the publish-time secret,
// national-id, or phone patterns. Prompt-injection heuristics are excluded so
// generated answers are only blocked for credential-like leaks.
func ContainsSensitiveData(text string) bool {
	content := strings.TrimSpace(text)
	if content == "" {
		return false
	}
	return secretPattern.MatchString(content) || containsSecretValue(content) || containsPersonalNumber(content)
}

func findingCodes(findings []Finding) []string {
	codes := make([]string, 0, len(findings))
	for _, finding := range findings {
		codes = append(codes, finding.Code)
	}
	return codes
}
