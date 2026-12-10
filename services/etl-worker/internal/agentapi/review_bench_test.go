//go:build reviewbench

// Offline evaluation of SimpleReviewer against real documents already indexed
// in Elasticsearch. Read-only: nothing is written to Postgres, ES, or Qdrant.
// Run with: go test -tags reviewbench -run TestReviewBench -v ./internal/agentapi/
package agentapi

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"sort"
	"strings"
	"testing"
	"time"

	"ai-etl-pipeline/internal/agent"
	"ai-etl-pipeline/internal/config"
	"ai-etl-pipeline/internal/docstore"
	"ai-etl-pipeline/internal/knowledgecatalog"
	"ai-etl-pipeline/internal/store"
)

type benchLabel struct {
	DocID           string `json:"doc_id"`
	Name            string `json:"name"`
	Label           string `json:"label"`
	ExpectSensitive bool   `json:"expect_sensitive"`
}

type benchLabels struct {
	HypotheticalPurpose string       `json:"hypothetical_purpose"`
	Docs                []benchLabel `json:"docs"`
}

type benchResult struct {
	Config          string   `json:"config"`
	DocID           string   `json:"doc_id"`
	Name            string   `json:"name"`
	Label           string   `json:"label"`
	ExpectSensitive bool     `json:"expect_sensitive"`
	Chunks          int      `json:"chunks"`
	Status          string   `json:"status"`
	Recommendation  string   `json:"recommendation"`
	Risk            string   `json:"risk"`
	SpaceFit        string   `json:"space_fit"`
	KnowledgeUsable string   `json:"knowledge_usable"`
	KindLabel       string   `json:"kind_label"`
	FindingCodes    []string `json:"finding_codes"`
	ClassifierCalls int      `json:"classifier_calls"`
	ClassifierRaw   string   `json:"classifier_raw"`
	Error           string   `json:"error,omitempty"`
	Millis          int64    `json:"millis"`
}

type recordingClassifier struct {
	inner FitnessClassifier
	calls int
	last  fitnessClassification
	err   error
}

func (r *recordingClassifier) Classify(ctx context.Context, purpose, content string, remainingTokens int64) (fitnessClassification, error) {
	r.calls++
	r.last, r.err = r.inner.Classify(ctx, purpose, content, remainingTokens)
	return r.last, r.err
}

func fetchBenchChunks(esAddr, docID string) ([]store.StoredChunk, string, error) {
	body := fmt.Sprintf(`{"query":{"term":{"doc_id":%q}},"size":5000,"sort":[{"chunk_index":"asc"}],"_source":["chunk_id","chunk_index","content","generation_id","permission"]}`, docID)
	resp, err := http.Post(esAddr+"/documents_text_v2/_search", "application/json", strings.NewReader(body))
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	var parsed struct {
		Hits struct {
			Hits []struct {
				Source struct {
					ChunkID      string `json:"chunk_id"`
					ChunkIndex   int    `json:"chunk_index"`
					Content      string `json:"content"`
					GenerationID string `json:"generation_id"`
					Permission   string `json:"permission"`
				} `json:"_source"`
			} `json:"hits"`
		} `json:"hits"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, "", err
	}
	// A document can still have chunks from an older generation in the
	// index; keep only the generation with the most chunks, deduped by id.
	byGen := map[string]int{}
	for _, h := range parsed.Hits.Hits {
		byGen[h.Source.GenerationID]++
	}
	best, bestN := "", -1
	for g, n := range byGen {
		if n > bestN {
			best, bestN = g, n
		}
	}
	seen := map[string]bool{}
	chunks := []store.StoredChunk{}
	permission := ""
	for _, h := range parsed.Hits.Hits {
		if h.Source.GenerationID != best || seen[h.Source.ChunkID] {
			continue
		}
		seen[h.Source.ChunkID] = true
		if permission == "" {
			permission = h.Source.Permission
		}
		chunks = append(chunks, store.StoredChunk{
			ChunkID: h.Source.ChunkID, DocID: docID, TenantID: "default",
			DocumentVersionID: "bench-v", GenerationID: "bench-g",
			Content: h.Source.Content, Index: h.Source.ChunkIndex,
		})
	}
	sort.Slice(chunks, func(i, j int) bool { return chunks[i].Index < chunks[j].Index })
	return chunks, permission, nil
}

func TestReviewBench(t *testing.T) {
	raw, err := os.ReadFile(os.Getenv("REVIEW_BENCH_LABELS"))
	if err != nil {
		t.Fatalf("read labels: %v", err)
	}
	var labels benchLabels
	if err := json.Unmarshal(raw, &labels); err != nil {
		t.Fatalf("parse labels: %v", err)
	}
	model := os.Getenv("LLM_MODEL")
	llm, err := NewLLMFitnessClassifier(LLMFitnessClassifierOptions{
		Endpoint: os.Getenv("LLM_ENDPOINT"), APIKey: config.EnvSecret("LLM_API_KEY", ""),
		Model: model, Timeout: 60 * time.Second,
	})
	if err != nil {
		t.Fatalf("classifier: %v", err)
	}
	esAddr := os.Getenv("REVIEW_BENCH_ES")
	configs := []struct{ name, purpose string }{
		{"no_purpose", ""},
		{"with_purpose", labels.HypotheticalPurpose},
	}
	results := []benchResult{}
	for _, cfg := range configs {
		for _, doc := range labels.Docs {
			res := benchResult{Config: cfg.name, DocID: doc.DocID, Name: doc.Name, Label: doc.Label, ExpectSensitive: doc.ExpectSensitive}
			chunks, permission, err := fetchBenchChunks(esAddr, doc.DocID)
			res.Chunks = len(chunks)
			if err != nil || len(chunks) == 0 {
				res.Error = fmt.Sprintf("fetch chunks: %v (n=%d)", err, len(chunks))
				results = append(results, res)
				continue
			}
			candidate := reviewCandidateForChunks(t, chunks)
			rec := &recordingClassifier{inner: llm}
			reviewer, err := NewSimpleReviewer(
				&fakePublicationWorkflow{assessment: readyAssessment(candidate)},
				&fakeReviewDocuments{found: true, doc: docstore.Document{DocID: doc.DocID, Permission: permission, KnowledgeSpaceID: "user-uploads"}},
				&fakeReviewChunks{chunks: chunks}, rec, model,
				&fakeReviewSpaces{found: true, space: knowledgecatalog.Space{ID: "user-uploads", Purpose: cfg.purpose}},
			)
			if err != nil {
				t.Fatalf("reviewer: %v", err)
			}
			start := time.Now()
			report, err := reviewer.ReviewPublicationReport(context.Background(), agent.Actor{TenantID: "default"}, doc.DocID)
			res.Millis = time.Since(start).Milliseconds()
			if err != nil {
				res.Error = err.Error()
			}
			res.Status, res.Recommendation, res.Risk = report.Status, report.Recommendation, string(report.RiskLevel)
			res.SpaceFit, res.KnowledgeUsable, res.KindLabel = report.SpaceFit, report.KnowledgeUsable, report.KindLabel
			for _, f := range report.Findings {
				res.FindingCodes = append(res.FindingCodes, f.Code)
			}
			res.ClassifierCalls = rec.calls
			if rec.err != nil {
				res.ClassifierRaw = "error: " + rec.err.Error()
			} else {
				b, _ := json.Marshal(rec.last)
				res.ClassifierRaw = string(b)
			}
			t.Logf("[%s] %-28s label=%-9s -> %-13s usable=%-13s fit=%-9s findings=%v (%dms)",
				cfg.name, doc.Name, doc.Label, res.Recommendation, res.KnowledgeUsable, res.SpaceFit, res.FindingCodes, res.Millis)
			results = append(results, res)
		}
	}
	out, _ := json.MarshalIndent(results, "", "  ")
	if err := os.WriteFile(os.Getenv("REVIEW_BENCH_OUT"), out, 0o644); err != nil {
		t.Fatalf("write results: %v", err)
	}
}
