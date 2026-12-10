package releasecenter

import (
	"regexp"
	"strings"
)

const (
	SpaceFitMatch     = "match"
	SpaceFitMismatch  = "mismatch"
	SpaceFitUncertain = "uncertain"

	KnowledgeUseUsable       = "usable"
	KnowledgeUseNotKnowledge = "not_knowledge"
	KnowledgeUseIncomplete   = "incomplete"

	spaceMismatchCode          = "space_mismatch"
	spaceFitUncertainCode      = "space_fit_uncertain"
	notKnowledgeCode           = "not_knowledge"
	incompleteKnowledgeCode    = "incomplete_knowledge"
	fitnessEvidenceMissingCode = "fitness_evidence_missing"
)

type FitnessInput struct {
	Purpose         string
	SpaceFit        string
	KnowledgeUsable string
	KindLabel       string
	EvidenceRefs    []string
	ChunkIDs        []string
	Content         string
}

type FitnessResult struct {
	SpaceFit        string
	KnowledgeUsable string
	KindLabel       string
	EvidenceRefs    []string
	Configured      bool
	Risk            RiskLevel
	Recommendation  string
	Findings        []Finding
}

// EvaluateKnowledgeFitness records whether a document belongs in this knowledge
// space and can be used as formal knowledge. Material type labels are optional
// notes for humans and never a publish switch. Matching is only configured
// when the space owner has written a purpose.
func EvaluateKnowledgeFitness(in FitnessInput) FitnessResult {
	result := FitnessResult{
		KindLabel:       clipRunes(in.KindLabel, 80),
		Risk:            RiskLow,
		Recommendation:  "publish",
		Findings:        []Finding{},
		EvidenceRefs:    validFitnessEvidence(in.EvidenceRefs, in.ChunkIDs),
		Configured:      strings.TrimSpace(in.Purpose) != "",
		KnowledgeUsable: normalizeKnowledgeUse(in.KnowledgeUsable),
	}
	if result.KnowledgeUsable == "" {
		result.KnowledgeUsable = KnowledgeUseUsable
	}
	if LooksLikeInformalMaterial(in.Content) && result.KnowledgeUsable == KnowledgeUseUsable {
		result.KnowledgeUsable = KnowledgeUseNotKnowledge
	}
	if result.Configured {
		result.SpaceFit = normalizeSpaceFit(in.SpaceFit)
		if result.SpaceFit == "" {
			result.SpaceFit = SpaceFitUncertain
		}
	}

	evidenceRef := ""
	if len(result.EvidenceRefs) > 0 {
		evidenceRef = result.EvidenceRefs[0]
	} else if len(in.EvidenceRefs) == 0 && len(in.ChunkIDs) > 0 {
		evidenceRef = strings.TrimSpace(in.ChunkIDs[0])
		if evidenceRef != "" {
			result.EvidenceRefs = []string{evidenceRef}
		}
	}

	block := func(code, summary string) {
		ref := evidenceRef
		if strings.TrimSpace(ref) == "" {
			code = fitnessEvidenceMissingCode
			summary = "适合性判断缺少原文依据"
		}
		result.Findings = append(result.Findings, Finding{Code: code, Severity: "medium", Summary: summary, EvidenceRef: ref})
		result.Recommendation = "needs_info"
		if riskRank(result.Risk) < riskRank(RiskMedium) {
			result.Risk = RiskMedium
		}
	}

	if strings.TrimSpace(evidenceRef) == "" {
		block(fitnessEvidenceMissingCode, "适合性判断缺少原文依据")
		return result
	}
	if result.Configured {
		switch result.SpaceFit {
		case SpaceFitMismatch:
			block(spaceMismatchCode, "材料不适合进入当前知识空间")
		case SpaceFitUncertain:
			block(spaceFitUncertainCode, "无法确认材料是否适合当前知识空间")
		}
	}
	switch result.KnowledgeUsable {
	case KnowledgeUseNotKnowledge:
		block(notKnowledgeCode, "材料不能作为正式知识使用")
	case KnowledgeUseIncomplete:
		block(incompleteKnowledgeCode, "材料不完整，无法作为正式知识发布")
	}
	return result
}

func normalizeSpaceFit(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case SpaceFitMatch, SpaceFitMismatch, SpaceFitUncertain:
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return ""
	}
}

func normalizeKnowledgeUse(value string) string {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case KnowledgeUseUsable, KnowledgeUseNotKnowledge, KnowledgeUseIncomplete:
		return strings.ToLower(strings.TrimSpace(value))
	default:
		return ""
	}
}

func validFitnessEvidence(refs, chunkIDs []string) []string {
	allowed := map[string]bool{}
	for _, chunkID := range chunkIDs {
		chunkID = strings.TrimSpace(chunkID)
		if chunkID != "" {
			allowed[chunkID] = true
		}
	}
	out := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, ref := range refs {
		ref = strings.TrimSpace(ref)
		if ref == "" || !allowed[ref] || seen[ref] {
			continue
		}
		seen[ref] = true
		out = append(out, ref)
	}
	return out
}

func clipRunes(value string, max int) string {
	value = strings.TrimSpace(value)
	runes := []rune(value)
	if max <= 0 || len(runes) <= max {
		return value
	}
	return string(runes[:max])
}

var (
	informalDialoguePattern = regexp.MustCompile(`^([^：:]{1,12})[：:]([^：:]{1,40})$`)
	// A speaker is a name or nickname. Field labels in formal documents carry
	// numbering, list or bracket punctuation ("附件1", "二、体检地点",
	// "（一）本年度工作总结"), so those lines are not dialogue turns.
	informalSpeakerDisqualifier = regexp.MustCompile(`[0-9０-９、，,.．。()（）\[\]【】《》\s]`)
	informalAcknowledgement     = regexp.MustCompile(`^(好的|好|收到|嗯+|哈哈+|(?i:ok)|谢谢|没问题|行|可以)`)
)

const informalEndParticles = "吗呢吧啊呀哈嘛啦哦"

// LooksLikeInformalMaterial reports chat logs and similar informal material
// that must not be treated as formal knowledge, even if the classifier
// omitted the not_knowledge label.
//
// OPEN-31: this used to count any three "short label：short value" lines as a
// chat log. Formal notices are full of exactly that shape -- "抄送：公司董事会",
// "附件1：组织架构图", "联系电话：…", "体检地点：…" -- so the offline review
// benchmark saw it overrule the classifier's "usable" on 9-10 of 23 genuine
// company notices. A chat log differs in who is speaking and how: the speaker
// is a name, not a numbered field, and at least two different people say
// something conversational (a question or exclamation, a sentence-final
// particle, or an acknowledgement like 收到/好的). An FAQ has questions from
// only one "speaker" (问) and so does not qualify.
func LooksLikeInformalMaterial(content string) bool {
	if strings.Contains(content, "聊天记录") || strings.Contains(content, "即时通讯") {
		return true
	}
	turns := 0
	conversationalSpeakers := map[string]struct{}{}
	for _, line := range strings.Split(content, "\n") {
		match := informalDialoguePattern.FindStringSubmatch(strings.TrimSpace(line))
		if match == nil || informalSpeakerDisqualifier.MatchString(match[1]) {
			continue
		}
		turns++
		if conversationalTurn(match[2]) {
			conversationalSpeakers[match[1]] = struct{}{}
		}
	}
	return turns >= 3 && len(conversationalSpeakers) >= 2
}

// conversationalTurn reports a message that reads as spoken rather than as a
// field value. "~" is deliberately not a marker: specifications use it for
// ranges ("测量范围：10~30000m").
func conversationalTurn(message string) bool {
	message = strings.TrimSpace(message)
	if strings.ContainsAny(message, "？?！!") {
		return true
	}
	core := strings.TrimRight(message, "。.，,；;… ")
	if core == "" {
		return false
	}
	runes := []rune(core)
	if strings.ContainsRune(informalEndParticles, runes[len(runes)-1]) {
		return true
	}
	return informalAcknowledgement.MatchString(core)
}
