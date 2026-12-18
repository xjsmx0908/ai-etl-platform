package main

import (
	"path/filepath"
	"testing"
)

func TestFixedReplayReachesRequiredEvidence(testingT *testing.T) {
	path := filepath.Join("..", "..", "..", "..", "scripts", "fixtures", "qa-incident-eval.json")
	cases, err := loadIncidents(path)
	if err != nil {
		testingT.Fatal(err)
	}
	for index := range cases {
		incidentCase := &cases[index]
		testingT.Run(incidentCase.ID, func(testingT *testing.T) {
			replay := newReplay(incidentCase)
			if len(replay.observed) != 1 || replay.observed[0].Source != "answer" {
				testingT.Fatalf("initial evidence = %+v, want only the answer", replay.observed)
			}
			replay.runFixed()
			if len(replay.attempts) > lookupBudget {
				testingT.Errorf("fixed replay made %d attempts with a budget of %d", len(replay.attempts), lookupBudget)
			}
			result := scoreDiagnosis(incidentCase, replay.observed, diagnosis{})
			if !result.EvidenceComplete {
				testingT.Errorf("fixed replay missed required evidence: observed %+v", replay.observed)
			}
		})
	}
}

func TestFixedReplayUsesLookupBudget(testingT *testing.T) {
	incidentCase := testReplayIncident()
	incidentCase.Records[0].Text = "See RELEASE-ABSENT1, RELEASE-ABSENT2, RELEASE-ABSENT3, RELEASE-ABSENT4 and RELEASE-QA900."
	replay := newReplay(&incidentCase)
	replay.runFixed()
	if len(replay.attempts) != lookupBudget || len(replay.observed) != 1 {
		testingT.Fatalf("fixed replay observed %d records across %d attempts, want one record across %d attempts", len(replay.observed), len(replay.attempts), lookupBudget)
	}
}

func TestLookupRequiresObservedReference(testingT *testing.T) {
	incidentCase := testReplayIncident()
	replay := newReplay(&incidentCase)
	if _, err := replay.lookup("index", "INDEX-QA900"); err == nil {
		testingT.Fatal("guessed index lookup succeeded before its reference was observed")
	}
	if len(replay.observed) != 1 {
		testingT.Fatalf("guessed lookup added evidence: %+v", replay.observed)
	}
	if _, err := replay.lookup("release", "RELEASE-QA900"); err != nil {
		testingT.Fatalf("release reference from the answer failed: %v", err)
	}
	if found, err := replay.lookup("index", "INDEX-QA900"); err != nil || found.ID != "EVIDENCE-QA900-03" {
		testingT.Fatalf("index reference from the release returned %+v, %v", found, err)
	}
}

func TestFailedLookupsConsumeBudget(testingT *testing.T) {
	incidentCase := testReplayIncident()
	replay := newReplay(&incidentCase)
	for attempt := 0; attempt < lookupBudget; attempt++ {
		if _, err := replay.lookup("index", "INDEX-QA900"); err == nil {
			testingT.Fatalf("unlinked lookup succeeded on attempt %d", attempt+1)
		}
	}
	if _, err := replay.lookup("release", "RELEASE-QA900"); err == nil {
		testingT.Fatal("linked lookup succeeded after exhausting the lookup budget")
	}
}

func TestScoreDiagnosisSeparatesCoverageFromCitations(testingT *testing.T) {
	incidentCase := testReplayIncident()
	replay := newReplay(&incidentCase)
	output := diagnosis{
		Disposition: incidentCase.Expected.Disposition,
		Reason:      "The published version and returned index generation differ.",
		Evidence:    append([]string(nil), incidentCase.Expected.RequiredEvidence...),
	}
	if result := scoreDiagnosis(&incidentCase, replay.observed, output); result.EvidenceComplete || result.CitationsValid || result.Pass {
		testingT.Errorf("result accepts evidence that was never looked up: %+v", result)
	}

	replay.runFixed()
	if result := scoreDiagnosis(&incidentCase, replay.observed, output); !result.Pass {
		testingT.Errorf("result rejects fully supported diagnosis: %+v", result)
	}

	output.Evidence = output.Evidence[:len(output.Evidence)-1]
	if result := scoreDiagnosis(&incidentCase, replay.observed, output); !result.EvidenceComplete || !result.CitationsValid || result.Pass {
		testingT.Errorf("result accepts a diagnosis missing a required citation: %+v", result)
	}

	output.Evidence = append(output.Evidence, "EVIDENCE-NOT-FOUND")
	if result := scoreDiagnosis(&incidentCase, replay.observed, output); !result.DispositionCorrect || !result.EvidenceComplete || result.CitationsValid || result.Pass {
		testingT.Errorf("result conflates retrieval coverage and invented citations: %+v", result)
	}
}

func testReplayIncident() incident {
	return incident{
		ID:     "QA900",
		Origin: "synthetic",
		Report: "An answer used old material.",
		Records: []record{
			{ID: "EVIDENCE-QA900-01", Source: "answer", Lookup: "An answer used old material.", Text: "The answer used the older version. See RELEASE-QA900."},
			{ID: "EVIDENCE-QA900-02", Source: "release", Lookup: "RELEASE-QA900", Text: "The newer version was published. See INDEX-QA900."},
			{ID: "EVIDENCE-QA900-03", Source: "index", Lookup: "INDEX-QA900", Text: "The query cited the older index generation."},
		},
		Expected: expected{
			Disposition:      "stale_projection",
			RequiredEvidence: []string{"EVIDENCE-QA900-01", "EVIDENCE-QA900-02", "EVIDENCE-QA900-03"},
		},
	}
}
