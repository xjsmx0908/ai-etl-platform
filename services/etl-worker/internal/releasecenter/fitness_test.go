package releasecenter

import "strings"
import "testing"

func TestEvaluateKnowledgeFitnessAllowsPublishWhenPurposeMissing(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		KnowledgeUsable: KnowledgeUseUsable,
		KindLabel:       "会议纪要",
		EvidenceRefs:    []string{"chunk-1"},
		ChunkIDs:        []string{"chunk-1"},
	})
	if result.Configured || result.SpaceFit != "" || result.KnowledgeUsable != KnowledgeUseUsable || result.Recommendation != "publish" || result.Risk != RiskLow || len(result.Findings) != 0 {
		t.Fatalf("unconfigured space should not block: %+v", result)
	}
	if result.KindLabel != "会议纪要" {
		t.Fatalf("kind label was dropped: %+v", result)
	}
}

func TestEvaluateKnowledgeFitnessIgnoresKindLabelAsPublishSwitch(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		Purpose:         "只放已生效的人事制度",
		SpaceFit:        SpaceFitMatch,
		KnowledgeUsable: KnowledgeUseUsable,
		KindLabel:       "其他：出差报销流程图",
		EvidenceRefs:    []string{"chunk-1"},
		ChunkIDs:        []string{"chunk-1"},
	})
	if result.Recommendation != "publish" || len(result.Findings) != 0 || result.KindLabel != "其他：出差报销流程图" {
		t.Fatalf("kind label must not block publish: %+v", result)
	}
}

func TestEvaluateKnowledgeFitnessRequiresMatchWhenPurposeConfigured(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		Purpose:         "只放已生效的人事制度",
		KnowledgeUsable: KnowledgeUseUsable,
		EvidenceRefs:    []string{"chunk-1"},
		ChunkIDs:        []string{"chunk-1"},
	})
	if result.SpaceFit != SpaceFitUncertain || result.Recommendation != "needs_info" || len(result.Findings) != 1 || result.Findings[0].Code != spaceFitUncertainCode {
		t.Fatalf("configured space without a fit judgment should be uncertain: %+v", result)
	}
}

func TestEvaluateKnowledgeFitnessBlocksMismatchAndNotKnowledge(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		Purpose:         "只放已生效的人事制度",
		SpaceFit:        SpaceFitMismatch,
		KnowledgeUsable: KnowledgeUseNotKnowledge,
		EvidenceRefs:    []string{"chunk-9"},
		ChunkIDs:        []string{"chunk-9"},
	})
	if result.Recommendation != "needs_info" || result.Risk != RiskMedium || len(result.Findings) != 2 {
		t.Fatalf("mismatch and non-knowledge should both floor: %+v", result)
	}
	codes := findingCodes(result.Findings)
	if strings.Join(codes, ",") != spaceMismatchCode+","+notKnowledgeCode {
		t.Fatalf("unexpected findings: %v", codes)
	}
	if result.Findings[0].EvidenceRef != "chunk-9" {
		t.Fatalf("missing evidence: %+v", result.Findings)
	}
}

func TestEvaluateKnowledgeFitnessBlocksIncompleteKnowledgeWithoutPurpose(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		KnowledgeUsable: KnowledgeUseIncomplete,
		EvidenceRefs:    []string{"chunk-2"},
		ChunkIDs:        []string{"chunk-2"},
	})
	if result.Configured || result.Recommendation != "needs_info" || len(result.Findings) != 1 || result.Findings[0].Code != incompleteKnowledgeCode {
		t.Fatalf("incomplete knowledge should block even without purpose: %+v", result)
	}
}

func TestEvaluateKnowledgeFitnessRejectsUnknownEvidence(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		Purpose:         "制度库",
		SpaceFit:        SpaceFitMatch,
		KnowledgeUsable: KnowledgeUseUsable,
		EvidenceRefs:    []string{"old-chunk"},
		ChunkIDs:        []string{"chunk-1"},
	})
	if result.Recommendation != "needs_info" || len(result.Findings) != 1 || result.Findings[0].Code != fitnessEvidenceMissingCode {
		t.Fatalf("unknown evidence must not be rewritten onto another chunk: %+v", result)
	}
}

func TestEvaluateKnowledgeFitnessFailsClosedWithoutChunkEvidence(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		Purpose:         "制度库",
		SpaceFit:        SpaceFitMatch,
		KnowledgeUsable: KnowledgeUseUsable,
	})
	if result.Recommendation != "needs_info" || len(result.Findings) != 1 || result.Findings[0].Code != fitnessEvidenceMissingCode {
		t.Fatalf("missing evidence was not blocked: %+v", result)
	}
}

func TestEvaluateKnowledgeFitnessBlocksInformalMaterialEvenWhenPlannerSaysUsable(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		KnowledgeUsable: KnowledgeUseUsable,
		EvidenceRefs:    []string{"chunk-1"},
		ChunkIDs:        []string{"chunk-1"},
		Content:         "张三：晚上团建去哪吃？\n李四：随便，烧烤吧。\n王五：行，那我订位置。\n这是即时通讯聊天记录，不能当成可检索的业务知识使用。",
	})
	if result.KnowledgeUsable != KnowledgeUseNotKnowledge || result.Recommendation != "needs_info" || len(result.Findings) != 1 || result.Findings[0].Code != notKnowledgeCode {
		t.Fatalf("informal material must not publish as usable knowledge: %+v", result)
	}
}

// OPEN-31: real chat logs are still recognised without the 聊天记录 keyword.
func TestLooksLikeInformalMaterialRecognisesChatWithoutKeyword(t *testing.T) {
	cases := map[string]string{
		"three-person chat": "张三：晚上团建去哪吃？\n李四：随便，烧烤吧。\n王五：行，那我订位置。",
		"two-person chat":   "小王：方案发你了\n小李：收到\n小王：看完给我回个话哈\n小李：好的",
		"group replies":     "组长：明天九点开会，别迟到！\n张三：收到\n李四：好的\n王五：收到",
	}
	for name, content := range cases {
		if !LooksLikeInformalMaterial(content) {
			t.Fatalf("%s should be recognised as informal material", name)
		}
	}
}

func TestLooksLikeInformalMaterialAcceptsFormalLabelValueLines(t *testing.T) {
	cases := map[string]string{
		"notice footer":       "工作联系人：\n联系电话：19900000000\n联系电话：19800000000\n附件：1.《年度工作总结》\n抄送：行政办公室",
		"attachments":         "附件1：组织架构图\n附件2：岗位职责表\n抄送：行政办公室、财务部",
		"numbered items":      "二、体检地点：示例体检中心\n四、体检项目：详见附件2—体检项目明细。\nALT:丙氨酸转移酶\nAST：门冬氨酸转移酶",
		"faq":                 "问：借书证丢了怎么办？\n答：到服务台挂失。\n问：补办要多久？\n答：一般十个工作日。",
		"specification table": "测量范围：10~30000m\n温度测量范围：-40~60℃\n湿度测量范围：0~100%RH",
	}
	for name, content := range cases {
		if LooksLikeInformalMaterial(content) {
			t.Fatalf("%s must not be treated as a chat log", name)
		}
	}
}

func TestEvaluateKnowledgeFitnessKeepsFormalNoticeUsable(t *testing.T) {
	result := EvaluateKnowledgeFitness(FitnessInput{
		KnowledgeUsable: KnowledgeUseUsable,
		EvidenceRefs:    []string{"chunk-1"},
		ChunkIDs:        []string{"chunk-1"},
		Content:         "年度工作总结通知\n联系电话：19900000000\n联系电话：19800000000\n附件：工作总结模板\n抄送：行政办公室",
	})
	if result.KnowledgeUsable != KnowledgeUseUsable || result.Recommendation != "publish" {
		t.Fatalf("a formal notice must keep the classifier's usable verdict: %+v", result)
	}
}
