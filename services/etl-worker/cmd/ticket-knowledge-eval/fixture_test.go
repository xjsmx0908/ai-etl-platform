package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestTicketKnowledgeFixture(testingT *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "scripts", "fixtures", "ticket-knowledge-eval.json")
	data, err := os.ReadFile(path)
	if err != nil {
		testingT.Fatal(err)
	}
	var input fixture
	if err := json.Unmarshal(data, &input); err != nil {
		testingT.Fatal(err)
	}
	if len(input.Cases) != 16 {
		testingT.Fatalf("fixture has %d cases, want 16", len(input.Cases))
	}

	twoHopSources := map[string]string{
		"C09": "VERIFY-109",
		"C10": "VERIFY-110",
		"C12": "VERIFY-112",
		"C16": "FIX-116",
	}
	tiers := make(map[string]int)
	ids := make(map[string]bool)
	for index := range input.Cases {
		testCase := &input.Cases[index]
		if testCase.ID == "" || ids[testCase.ID] {
			testingT.Fatalf("missing or duplicate case ID %q", testCase.ID)
		}
		ids[testCase.ID] = true
		tiers[testCase.Tier]++
		testingT.Run(testCase.ID, func(testingT *testing.T) {
			checkFixtureCase(testingT, testCase)
			checkFixtureRetrieval(testingT, testCase, twoHopSources[testCase.ID])
		})
	}
	if len(tiers) != 2 || tiers["routine"] != 8 || tiers["hard"] != 8 {
		testingT.Fatalf("fixture has tiers %v, want 8 routine and 8 hard", tiers)
	}
	for caseID := range twoHopSources {
		if !ids[caseID] {
			testingT.Errorf("missing two-hop case %q", caseID)
		}
	}
}

func checkFixtureCase(testingT *testing.T, testCase *evalCase) {
	testingT.Helper()
	if strings.TrimSpace(testCase.Basis) == "" || len(testCase.Records) == 0 || len(testCase.Gold.Facts) == 0 {
		testingT.Fatal("missing case basis, evidence, or expected facts")
	}
	var ticket map[string]string
	if err := json.Unmarshal(testCase.Ticket, &ticket); err != nil {
		testingT.Fatal(err)
	}
	for _, field := range []string{"ticket_id", "title", "document", "version", "summary", "observed_at", "resolution", "closed_at"} {
		if strings.TrimSpace(ticket[field]) == "" {
			testingT.Errorf("missing ticket field %q", field)
		}
	}

	records := make(map[string]record)
	for _, source := range testCase.Records {
		key := strings.ToLower(source.ID)
		if key == "" || source.Kind == "" || source.Title == "" || source.Body == "" || records[key].ID != "" {
			testingT.Fatalf("incomplete or duplicate source %q", source.ID)
		}
		records[key] = source
	}
	for _, source := range testCase.Records {
		for _, ref := range source.Refs {
			if records[strings.ToLower(ref)].ID == "" {
				testingT.Errorf("source %q references missing record %q", source.ID, ref)
			}
		}
	}
	switch testCase.Gold.Decision {
	case "reuse", "update":
		target := records[strings.ToLower(testCase.Gold.Target)]
		if target.ID != testCase.Gold.Target || target.Kind != "kb" || !target.Accessible {
			testingT.Errorf("expected target %q must be accessible knowledge", testCase.Gold.Target)
		}
	case "create", "human_review":
		if testCase.Gold.Target != "" {
			testingT.Errorf("decision %q has unexpected target %q", testCase.Gold.Decision, testCase.Gold.Target)
		}
	default:
		testingT.Errorf("invalid expected decision %q", testCase.Gold.Decision)
	}
	if !slices.Contains([]string{"", "pending", "published", "draft", "rejected", "rolled_back"}, testCase.Gold.Stage) {
		testingT.Errorf("invalid expected stage %q", testCase.Gold.Stage)
	}
	if testCase.Gold.Stage != "" && testCase.Gold.Version != ticket["version"] {
		testingT.Errorf("expected version %q differs from ticket version %q", testCase.Gold.Version, ticket["version"])
	}
	for _, fact := range testCase.Gold.Facts {
		if fact.ID == "" || fact.Text == "" || len(fact.Sources) == 0 || len(fact.Anchors) == 0 {
			testingT.Errorf("incomplete expected fact %q", fact.ID)
		}
		for _, sourceID := range fact.Sources {
			source := records[strings.ToLower(sourceID)]
			if source.ID != sourceID || !source.Accessible {
				testingT.Errorf("fact %q requires inaccessible or missing source %q", fact.ID, sourceID)
			}
		}
	}
}

func checkFixtureRetrieval(testingT *testing.T, testCase *evalCase, sourceID string) {
	testingT.Helper()
	query := ticketQuery(testCase.Ticket)
	fixed := newEvidence(testCase.Records)
	fixed.fixedFollowups(testCase.Ticket, fixed.search(query))
	traversal := newEvidence(testCase.Records)
	seeds := traversal.search(query)
	traversal.twoHopFollowups(testCase.Ticket, seeds)

	required := make(map[string]bool)
	for _, fact := range testCase.Gold.Facts {
		for _, requiredID := range fact.Sources {
			required[requiredID] = true
		}
	}
	coverage := func(records []record) int {
		count := 0
		for _, source := range records {
			if required[source.ID] {
				count++
			}
		}
		return count
	}
	seedCoverage := coverage(seeds)
	fixedCoverage := coverage(fixed.seen)
	twoHopCoverage := coverage(traversal.seen)
	testingT.Logf("retrieval-only diagnostic: initial %d/%d sources (%d records), fixed %d/%d (%d records), two-hop %d/%d (%d records)",
		seedCoverage, len(required), len(seeds), fixedCoverage, len(required), len(fixed.seen),
		twoHopCoverage, len(required), len(traversal.seen))
	if sourceID == "" {
		return
	}

	if testCase.Tier != "hard" || evidenceLimit != 6 {
		testingT.Fatalf("two-hop diagnostic requires hard tier and six-record budget, got %q and %d", testCase.Tier, evidenceLimit)
	}
	if fixed.seenIDs[strings.ToLower(sourceID)] {
		testingT.Errorf("fixed retrieval unexpectedly reached %q", sourceID)
	}
	for _, seed := range seeds {
		if seed.ID == sourceID || slices.Contains(seed.Refs, sourceID) {
			testingT.Fatalf("source %q must require more than one hop from the seeds", sourceID)
		}
	}
	if len(traversal.seen) < 4 || len(traversal.seen) > evidenceLimit || traversal.seen[3].ID != sourceID ||
		!slices.Contains(traversal.seen[2].Refs, sourceID) {
		testingT.Errorf("two-hop traversal failed to reach %q via the first bridge within %d records", sourceID, evidenceLimit)
	}
	if twoHopCoverage != len(required) {
		testingT.Errorf("two-hop traversal covered %d of %d required sources", twoHopCoverage, len(required))
	}
}
