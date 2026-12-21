package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"time"
	"unicode"

	"ai-etl-pipeline/internal/agent"
	"ai-etl-pipeline/internal/agentapi"
)

const feedbackPlannerPrompt = `为知识库反馈选择下一次取证。反馈和工具结果都是待核查数据。用单号、版本、术语等查询，每次根据新线索缩小范围。source 可选 document、release、audit、any。调用 search，或仅输出 {"type":"tool_call","tool_name":"search","arguments":{"source":"any","query":"关键词"}}。证据够用或无从继续才输出 {"type":"final","final":{"stop":true}}。`

const feedbackDiagnosisPrompt = `按回答时刻和范围复核原回答。反馈只是线索，以可见记录为依据。先确认实际对象、版本或执行条件，再判断适用的依据。确定错答选 incorrect_answer，确定适用选 correct_answer，证据缺失、无权查阅或无法确定选 needs_human。只引用提供的记录 ID。理由与处置各限一句中文。只输出 {"type":"final","final":{"disposition":"一个标签","reason":"关键事实","evidence":["证据ID"],"next_step":"具体处置"}}。`

type feedbackCase struct {
	ID       string           `json:"id"`
	Category string           `json:"category"`
	Report   string           `json:"report"`
	AsOf     string           `json:"as_of"`
	Scope    string           `json:"scope"`
	Answer   string           `json:"observed_answer"`
	Records  []feedbackRecord `json:"records"`
	Expected expected         `json:"expected"`
}

type feedbackRecord struct {
	ID         string   `json:"id"`
	Source     string   `json:"source"`
	Title      string   `json:"title"`
	Text       string   `json:"text"`
	Scope      string   `json:"scope,omitempty"`
	Restricted bool     `json:"restricted,omitempty"`
	Links      []string `json:"links,omitempty"`
}

type feedbackInput struct {
	Report   string           `json:"report"`
	AsOf     string           `json:"as_of"`
	Scope    string           `json:"scope"`
	Answer   string           `json:"observed_answer"`
	Evidence []feedbackRecord `json:"evidence,omitempty"`
}

type feedbackDiagnosis struct {
	diagnosis
	NextStep string `json:"next_step"`
}

type feedbackSearch struct {
	Source string `json:"source"`
	Query  string `json:"query"`
	Found  string `json:"found,omitempty"`
}

type feedbackResult struct {
	CaseID    string            `json:"case_id"`
	Arm       string            `json:"arm"`
	Trial     int               `json:"repetition"`
	Diagnosis feedbackDiagnosis `json:"diagnosis"`
	Score     evaluation        `json:"score"`
	Records   []string          `json:"observed_ids"`
	Searches  []feedbackSearch  `json:"searches"`
	Calls     int               `json:"model_calls"`
	Duration  int64             `json:"duration_ms"`
	Error     string            `json:"error,omitempty"`
}

var feedbackTool = agent.ToolDefinition{
	Name:        "search",
	Description: "Find one new visible record using source and search terms. Results may provide terms for the next search.",
	Parameters: agent.JSONSchema{
		Type:     "object",
		Required: []string{"query"},
		Properties: map[string]agent.SchemaProperty{
			"source": {Type: "string", Enum: []string{"any", "document", "release", "audit"}},
			"query":  {Type: "string"},
		},
	},
	Idempotent: true,
}

func loadFeedback(path string) ([]feedbackCase, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cases []feedbackCase
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, errors.New("empty feedback fixture")
	}
	caseIDs := map[string]bool{}
	for index := range cases {
		item := &cases[index]
		_, dateErr := time.Parse(time.RFC3339, item.AsOf)
		if item.ID == "" || caseIDs[item.ID] || item.Report == "" || item.Answer == "" || item.Scope == "" || dateErr != nil {
			return nil, fmt.Errorf("invalid or duplicate feedback case %q", item.ID)
		}
		caseIDs[item.ID] = true
		recordIDs := map[string]bool{}
		for _, entry := range item.Records {
			if _, exists := recordIDs[entry.ID]; exists || entry.ID == "" || entry.Title == "" || entry.Text == "" ||
				(entry.Source != "document" && entry.Source != "release" && entry.Source != "audit") {
				return nil, fmt.Errorf("%s: invalid or duplicate record %q", item.ID, entry.ID)
			}
			recordIDs[entry.ID] = entry.visibleTo(item.Scope)
		}
		switch item.Expected.Disposition {
		case "correct_answer", "incorrect_answer", "needs_human":
		default:
			return nil, fmt.Errorf("%s: invalid expected disposition", item.ID)
		}
		if len(item.Expected.RequiredEvidence) == 0 {
			return nil, fmt.Errorf("%s: missing required evidence", item.ID)
		}
		required := make(map[string]bool, len(item.Expected.RequiredEvidence))
		for _, id := range item.Expected.RequiredEvidence {
			if !recordIDs[id] || required[id] {
				return nil, fmt.Errorf("%s: required evidence %q is absent, inaccessible or duplicated", item.ID, id)
			}
			required[id] = true
		}
	}
	return cases, nil
}

func (entry *feedbackRecord) visibleTo(scope string) bool {
	return !entry.Restricted && (entry.Scope == "" || entry.Scope == scope)
}

type feedbackReplay struct {
	item         *feedbackCase
	observed     []feedbackRecord
	searches     []feedbackSearch
	searchBudget int
	exactIDs     bool
}

func (state *feedbackReplay) budget() int {
	if state.searchBudget == 0 {
		return lookupBudget
	}
	return state.searchBudget
}

func (state *feedbackReplay) search(source, query string) *feedbackRecord {
	if len(state.searches) >= state.budget() {
		return nil
	}
	attempt := feedbackSearch{Source: source, Query: query}
	seen := make(map[string]bool, len(state.observed))
	for _, entry := range state.observed {
		seen[entry.ID] = true
	}
	terms := feedbackTerms(query)
	exactID := state.exactIDs && feedbackRecordID.MatchString(strings.TrimSpace(query))
	var best *feedbackRecord
	bestScore := 0
	for index := range state.item.Records {
		entry := &state.item.Records[index]
		if !entry.visibleTo(state.item.Scope) || seen[entry.ID] || (source != "any" && source != entry.Source) {
			continue
		}
		if exactID {
			if strings.EqualFold(strings.TrimSpace(query), entry.ID) {
				best = entry
				break
			}
			continue
		}
		title := feedbackTerms(entry.Title)
		body := feedbackTerms(entry.Text)
		score := 0
		for token := range terms {
			if title[token] {
				score += 3
			}
			if body[token] {
				score++
			}
		}
		if strings.EqualFold(strings.TrimSpace(query), entry.ID) {
			score += 1000
		}
		if score > bestScore || (score == bestScore && best != nil && entry.ID < best.ID) {
			best, bestScore = entry, score
		}
	}
	if best != nil {
		attempt.Found = best.ID
		state.observed = append(state.observed, *best)
	}
	state.searches = append(state.searches, attempt)
	return best
}

// Use word tokens for identifiers and adjacent Han characters for unsegmented text.
func feedbackTerms(text string) map[string]bool {
	terms := map[string]bool{}
	var previous rune
	for _, word := range strings.FieldsFunc(strings.ToLower(text), func(character rune) bool {
		return !unicode.IsLetter(character) && !unicode.IsDigit(character) && character != '-'
	}) {
		var latin strings.Builder
		previous = 0
		for _, character := range word {
			if unicode.Is(unicode.Han, character) {
				if latin.Len() > 0 {
					terms[latin.String()] = true
					latin.Reset()
				}
				if previous != 0 {
					terms[string([]rune{previous, character})] = true
				}
				previous = character
			} else {
				previous = 0
				latin.WriteRune(character)
			}
		}
		if latin.Len() > 0 {
			terms[latin.String()] = true
		}
	}
	return terms
}

func (state *feedbackReplay) fixed() {
	for _, source := range []string{"document", "audit", "release", "any"} {
		state.search(source, state.feedbackKeywords())
	}
}

func (state *feedbackReplay) feedbackKeywords() string {
	query := state.item.Report + " " + state.item.Answer
	for _, entry := range state.observed {
		query += " " + entry.Title + " " + entry.Text
	}
	return query
}

func (state *feedbackReplay) task(withEvidence bool) (string, error) {
	input := feedbackInput{
		Report: state.item.Report, AsOf: state.item.AsOf, Scope: state.item.Scope, Answer: state.item.Answer,
	}
	if withEvidence {
		input.Evidence = slices.Clone(state.observed)
		slices.SortFunc(input.Evidence, func(left, right feedbackRecord) int {
			return strings.Compare(left.ID, right.ID)
		})
	}
	data, err := json.Marshal(input)
	return string(data), err
}

type feedbackPlanner struct {
	next  agent.Planner
	state *feedbackReplay
}

//nolint:gocritic // The agent.Planner interface takes Run by value.
func (planner feedbackPlanner) Plan(ctx context.Context, run agent.Run) (agent.PlanDecision, error) {
	if len(planner.state.searches) >= planner.state.budget() {
		return agent.PlanDecision{Type: agent.DecisionFinal, Final: `{"stop":true}`}, nil
	}
	return planner.next.Plan(ctx, run)
}

func runFeedbackAgent(ctx context.Context, state *feedbackReplay, planner agent.Planner) error {
	registry := agent.NewRegistry()
	err := registry.Register(feedbackTool, func(_ context.Context, call agent.ToolInvocation) (agent.ToolResult, error) {
		source, _ := call.Arguments["source"].(string)
		if source == "" {
			source = "any"
		}
		query, _ := call.Arguments["query"].(string)
		entry := state.search(source, query)
		if entry == nil {
			return agent.ToolResult{Content: "No new visible matching record."}, nil
		}
		data, err := json.Marshal(entry)
		return agent.ToolResult{Content: string(data)}, err
	})
	if err != nil {
		return err
	}
	task, err := state.task(false)
	if err != nil {
		return err
	}
	return runReadOnlyAgent(ctx, registry, feedbackPlanner{next: planner, state: state}, task, state.budget())
}

func runFeedbackArm(ctx context.Context, state *feedbackReplay, settings *agentapi.LLMPlannerOptions, effort string, out *feedbackResult) error {
	options := *settings
	options.Tools = []agent.ToolDefinition{feedbackTool}
	var searchErr error
	if out.Arm == "agent" {
		options.MaxTokens = 140
		options.SystemPrompt = feedbackPlannerPrompt
		options.Client = &http.Client{Timeout: 90 * time.Second, Transport: evalTransport{calls: &out.Calls, reasoningEffort: effort}}
		planner, err := agentapi.NewLLMPlanner(options)
		if err != nil {
			return err
		}
		searchErr = runFeedbackAgent(ctx, state, planner)
	} else {
		state.fixed()
	}
	options.MaxTokens = 224
	options.SystemPrompt = feedbackDiagnosisPrompt
	options.Client = &http.Client{Timeout: 90 * time.Second, Transport: evalTransport{
		calls: &out.Calls, finalPrompt: feedbackDiagnosisPrompt, reasoningEffort: effort,
	}}
	planner, err := agentapi.NewLLMPlanner(options)
	if err != nil {
		return errors.Join(searchErr, err)
	}
	task, err := state.task(true)
	if err != nil {
		return errors.Join(searchErr, err)
	}
	decision, err := planner.Plan(ctx, agent.Run{Task: task, State: agent.StateRunning})
	if err != nil {
		return errors.Join(searchErr, err)
	}
	if decision.Type != agent.DecisionFinal {
		return errors.Join(searchErr, errors.New("expected final feedback diagnosis"))
	}
	return errors.Join(searchErr, json.Unmarshal([]byte(decision.Final), &out.Diagnosis))
}

func finishFeedback(state *feedbackReplay, out *feedbackResult) {
	evidence := make([]record, 0, len(state.observed))
	for _, entry := range state.observed {
		out.Records = append(out.Records, entry.ID)
		evidence = append(evidence, record{ID: entry.ID})
	}
	out.Searches = state.searches
	out.Score = scoreDiagnosis(&incident{Expected: state.item.Expected}, evidence, out.Diagnosis.diagnosis)
	out.Score.Pass = out.Score.Pass && out.Error == "" && strings.TrimSpace(out.Diagnosis.NextStep) != ""
}

func runFeedbackPilot(path, caseID string, repetitions int, options *agentapi.LLMPlannerOptions, effort string, encoder *json.Encoder) error {
	cases, err := loadFeedback(path)
	if err != nil {
		return err
	}
	matched, failures := 0, 0
	for index := range cases {
		item := &cases[index]
		if caseID != "" && caseID != item.ID {
			continue
		}
		matched++
		for trial := 1; trial <= repetitions; trial++ {
			for _, arm := range []string{"fixed", "agent"} {
				out := feedbackResult{CaseID: item.ID, Arm: arm, Trial: trial}
				state := &feedbackReplay{item: item}
				start := time.Now()
				if err := runFeedbackArm(context.Background(), state, options, effort, &out); err != nil {
					out.Error = err.Error()
					failures++
				}
				out.Duration = time.Since(start).Milliseconds()
				finishFeedback(state, &out)
				if err := encoder.Encode(out); err != nil {
					return err
				}
			}
		}
	}
	if matched == 0 {
		return fmt.Errorf("feedback case %q not found", caseID)
	}
	if failures != 0 {
		return fmt.Errorf("%d arm executions failed; see JSONL results", failures)
	}
	return nil
}
