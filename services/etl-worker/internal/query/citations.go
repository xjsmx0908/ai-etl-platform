package query

import (
	"regexp"
	"strings"
	"unicode/utf8"

	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/retrieval"
)

func sourceContextsFromCandidates(candidates []retrieval.Candidate, documents map[string]docstore.Governance) []SourceContext {
	sources := make([]SourceContext, 0, len(candidates))
	for _, c := range candidates {
		source := SourceContext{
			ChunkID:           c.ChunkID,
			DocID:             c.DocID,
			Content:           c.Content,
			Score:             c.Score,
			TenantID:          c.TenantID,
			KnowledgeBase:     c.Metadata["knowledge_base_id"],
			ApplicableScope:   c.Metadata["applicable_scope"],
			DocumentVersionID: c.DocumentVersionID,
			GenerationID:      c.GenerationID,
		}
		if document, ok := documents[c.DocID]; ok {
			source.FileName = document.FileName
			source.EffectiveDate = effectiveDateString(document)
		}
		sources = append(sources, source)
	}
	return sources
}

var citationLinePattern = regexp.MustCompile(`^[ \t]*来源[:：][ \t]*([a-zA-Z0-9._-]+(?:[ \t]*[,，、][ \t]*[a-zA-Z0-9._-]+)*)$`)

// separateAnswerCitations removes the model's trailing citation list from the
// prose and resolves it against the retrieved documents by exact ID.
func separateAnswerCitations(answer string, sources []SourceContext) (string, []SourceContext) {
	citations := []SourceContext{}
	trimmed := strings.TrimRight(answer, "\r\n \t")
	start := strings.LastIndexByte(trimmed, '\n') + 1
	list := citationLinePattern.FindStringSubmatch(trimmed[start:])
	if list == nil {
		// Some models append the list directly after the final sentence.
		if end := strings.LastIndexAny(trimmed[start:], "。！？!?"); end >= 0 {
			_, size := utf8.DecodeRuneInString(trimmed[start+end:])
			start += end + size
			list = citationLinePattern.FindStringSubmatch(trimmed[start:])
		}
		if list == nil {
			return answer, citations
		}
	}

	namedDocs := make(map[string]struct{})
	for _, id := range strings.FieldsFunc(list[1], func(r rune) bool {
		return r == ',' || r == '，' || r == '、'
	}) {
		namedDocs[strings.TrimSpace(id)] = struct{}{}
	}
	for _, source := range sources {
		if _, named := namedDocs[source.DocID]; named {
			citations = append(citations, source)
			delete(namedDocs, source.DocID)
		}
	}
	return strings.TrimRight(trimmed[:start], "\r\n \t"), citations
}
