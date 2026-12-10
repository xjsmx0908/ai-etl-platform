package query

import (
	"reflect"
	"testing"
)

func TestSeparateAnswerCitations(t *testing.T) {
	sources := []SourceContext{
		{DocID: "doc-aaa", ChunkID: "a-1"},
		{DocID: "doc-aaa", ChunkID: "a-2"},
		{DocID: "DOC.b_2", ChunkID: "b-1"},
	}
	tests := []struct {
		name      string
		generated string
		answer    string
		chunkIDs  []string
	}{
		{
			name:      "trailing list",
			generated: "答案正文。\r\n\r\n来源：doc-aaa、DOC.b_2，doc-zzz, doc-aaa \r\n",
			answer:    "答案正文。",
			chunkIDs:  []string{"a-1", "b-1"},
		},
		{
			name:      "complete ID",
			generated: "答案正文。\n来源: doc-aaa123",
			answer:    "答案正文。",
		},
		{
			name:      "inline citation after a sentence",
			generated: "答案正文。来源: DOC.b_2",
			answer:    "答案正文。",
			chunkIDs:  []string{"b-1"},
		},
		{
			name:      "marker in prose",
			generated: "文档里写着来源: doc-aaa",
			answer:    "文档里写着来源: doc-aaa",
		},
		{
			name:      "marker before final paragraph",
			generated: "答案正文。\n来源: doc-aaa\n还有一段正文。",
			answer:    "答案正文。\n来源: doc-aaa\n还有一段正文。",
		},
		{
			name:      "no marker",
			generated: "答案正文。\n",
			answer:    "答案正文。\n",
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			answer, citations := separateAnswerCitations(test.generated, sources)
			if answer != test.answer {
				t.Fatalf("answer = %q, want %q", answer, test.answer)
			}
			var chunkIDs []string
			for _, citation := range citations {
				chunkIDs = append(chunkIDs, citation.ChunkID)
			}
			if !reflect.DeepEqual(chunkIDs, test.chunkIDs) {
				t.Fatalf("cited chunks = %v, want %v", chunkIDs, test.chunkIDs)
			}
		})
	}
}
