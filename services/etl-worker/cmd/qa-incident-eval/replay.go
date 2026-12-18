package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"regexp"
	"strings"
)

const lookupBudget = 4

var recordReference = regexp.MustCompile(`\b(RELEASE|INDEX|CATALOG|AUDIT)-[A-Z0-9]+(?:-[A-Z0-9]+)*\b`)

type incident struct {
	ID       string   `json:"id"`
	Origin   string   `json:"origin"`
	Report   string   `json:"report"`
	Records  []record `json:"records"`
	Expected expected `json:"expected"`
}

type record struct {
	ID     string `json:"id"`
	Source string `json:"source"`
	Lookup string `json:"lookup"`
	Text   string `json:"text"`
}

type expected struct {
	Disposition      string   `json:"disposition"`
	RequiredEvidence []string `json:"required_evidence"`
}

type diagnosis struct {
	Disposition string   `json:"disposition"`
	Reason      string   `json:"reason"`
	Evidence    []string `json:"evidence"`
}

type evaluation struct {
	DispositionCorrect bool `json:"disposition_correct"`
	EvidenceComplete   bool `json:"evidence_complete"`
	CitationsValid     bool `json:"citations_valid"`
	Pass               bool `json:"pass"`
}

type reference struct {
	Source string `json:"source"`
	Key    string `json:"key"`
}

type replay struct {
	records  []record
	observed []record
	attempts []reference
	tried    map[reference]bool
}

func loadIncidents(path string) ([]incident, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var cases []incident
	if err := json.Unmarshal(raw, &cases); err != nil {
		return nil, err
	}
	if len(cases) == 0 {
		return nil, errors.New("empty incident fixture")
	}
	caseIDs := map[string]bool{}
	for _, item := range cases {
		if item.ID == "" || caseIDs[item.ID] || item.Origin == "" || item.Report == "" {
			return nil, fmt.Errorf("invalid or duplicate incident %q", item.ID)
		}
		caseIDs[item.ID] = true
		answerCount := 0
		recordIDs := map[string]bool{}
		lookups := map[reference]bool{}
		for _, source := range item.Records {
			key := reference{Source: source.Source, Key: source.Lookup}
			if source.ID == "" || source.Text == "" || recordIDs[source.ID] || lookups[key] {
				return nil, fmt.Errorf("%s: invalid or duplicate evidence %q", item.ID, source.ID)
			}
			recordIDs[source.ID] = true
			lookups[key] = true
			if source.Source == "answer" && source.Lookup == item.Report {
				answerCount++
			} else if parsed, ok := parseReference(source.Lookup); !ok || parsed != key {
				return nil, fmt.Errorf("%s: invalid lookup %q", item.ID, source.Lookup)
			}
		}
		if answerCount != 1 || item.Expected.Disposition == "" || len(item.Expected.RequiredEvidence) == 0 {
			return nil, fmt.Errorf("%s: missing initial answer or expected outcome", item.ID)
		}
		for _, id := range item.Expected.RequiredEvidence {
			if !recordIDs[id] {
				return nil, fmt.Errorf("%s: required evidence %q is absent", item.ID, id)
			}
		}
	}
	return cases, nil
}

func newReplay(item *incident) *replay {
	replay := &replay{records: item.Records, tried: make(map[reference]bool)}
	for _, entry := range item.Records {
		if entry.Source == "answer" && entry.Lookup == item.Report {
			replay.observed = append(replay.observed, entry)
			break
		}
	}
	return replay
}

func parseReference(key string) (reference, bool) {
	match := recordReference.FindStringSubmatch(key)
	if len(match) == 0 || match[0] != key {
		return reference{}, false
	}
	return reference{Source: strings.ToLower(match[1]), Key: key}, true
}

func (replay *replay) available() []reference {
	seen := map[reference]bool{}
	var keys []reference
	for index := len(replay.observed) - 1; index >= 0; index-- {
		for _, match := range recordReference.FindAllStringSubmatch(replay.observed[index].Text, -1) {
			key := reference{Source: strings.ToLower(match[1]), Key: match[0]}
			if !seen[key] && !replay.tried[key] {
				keys = append(keys, key)
				seen[key] = true
			}
		}
	}
	return keys
}

func (replay *replay) lookup(source, key string) (record, error) {
	if len(replay.attempts) >= lookupBudget {
		return record{}, errors.New("lookup budget exhausted")
	}
	target := reference{Source: source, Key: key}
	available := replay.available()
	replay.attempts = append(replay.attempts, target)
	for _, candidate := range available {
		if candidate != target {
			continue
		}
		replay.tried[target] = true
		for _, entry := range replay.records {
			if entry.Source == source && entry.Lookup == key {
				replay.observed = append(replay.observed, entry)
				return entry, nil
			}
		}
	}
	return record{}, errors.New("no accessible record for an untried reference")
}

func (replay *replay) runFixed() {
	for len(replay.attempts) < lookupBudget {
		keys := replay.available()
		if len(keys) == 0 {
			return
		}
		_, _ = replay.lookup(keys[0].Source, keys[0].Key)
	}
}

func scoreDiagnosis(item *incident, observed []record, result diagnosis) evaluation {
	seen := make(map[string]bool, len(observed))
	for _, entry := range observed {
		seen[entry.ID] = true
	}
	score := evaluation{
		DispositionCorrect: result.Disposition == item.Expected.Disposition,
		EvidenceComplete:   true,
		CitationsValid:     len(result.Evidence) > 0,
	}
	cited := make(map[string]bool, len(result.Evidence))
	for _, id := range result.Evidence {
		score.CitationsValid = score.CitationsValid && seen[id]
		cited[id] = true
	}
	requiredCited := true
	for _, id := range item.Expected.RequiredEvidence {
		score.EvidenceComplete = score.EvidenceComplete && seen[id]
		requiredCited = requiredCited && cited[id]
	}
	score.Pass = score.DispositionCorrect && score.EvidenceComplete && score.CitationsValid &&
		requiredCited && strings.TrimSpace(result.Reason) != ""
	return score
}
