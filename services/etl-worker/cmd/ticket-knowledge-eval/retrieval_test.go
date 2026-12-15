package main

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestEvidenceReturnsOnlyNewAccessibleRecords(testingT *testing.T) {
	records := []record{
		{ID: "KB-1", Title: "Pending publishing", Accessible: true, Refs: []string{"R-1", "SECRET", "MISSING"}},
		{ID: "R-1", Title: "Publishing audit", Accessible: true},
		{ID: "R-2", Title: "Projection audit", Accessible: true},
		{ID: "R-3", Title: "Verification log", Accessible: true},
		{ID: "SECRET", Title: "Pending publishing credentials", Accessible: false},
	}
	db := newEvidence(records)
	seeds := db.search("pending publishing")
	checkRecordIDs(testingT, seeds, "KB-1", "R-1")
	if !reflect.DeepEqual(seeds[0].Refs, []string{"R-1"}) || len(records[0].Refs) != 3 {
		testingT.Fatalf("unexpected reference projection: %v", seeds[0].Refs)
	}
	checkRecordIDs(testingT, db.read("SECRET, r-1, r-3 r-2"), "R-3", "R-2")
	checkRecordIDs(testingT, db.search("pending publishing"))
	checkRecordIDs(testingT, db.read("SECRET, MISSING, KB-1"))
}

func TestFixedFollowupsPrioritizeDirectReferencesAndRespectBudget(testingT *testing.T) {
	ticket := json.RawMessage(`{"document":"Zenith","description":"Publishing window", "review_count":2}`)
	if query := ticketQuery(ticket); query != "Publishing window Zenith" {
		testingT.Fatalf("ticketQuery returned %q", query)
	}
	db := newEvidence([]record{
		{ID: "A", Title: "Zenith publishing window", Accessible: true, Refs: []string{"V", "W"}},
		{ID: "B", Title: "Zenith publishing", Accessible: true, Refs: []string{"V"}},
		{ID: "C", Title: "Zenith window", Accessible: true},
		{ID: "D", Title: "Zenith window", Accessible: true},
		{ID: "E", Title: "Zenith window", Accessible: true},
		{ID: "V", Title: "Resolution", Accessible: true},
		{ID: "W", Title: "Verification", Accessible: true, Refs: []string{"LINK"}},
		{ID: "LINK", Title: "Detailed appendix", Accessible: true},
	})
	seeds := db.search(ticketQuery(ticket))
	checkRecordIDs(testingT, seeds, "A", "B")
	db.fixedFollowups(ticket, seeds)
	checkRecordIDs(testingT, db.seen, "A", "B", "V", "W", "C", "D")
	checkRecordIDs(testingT, db.read("E, LINK"))
	checkRecordIDs(testingT, db.search("Zenith"))
}

func checkRecordIDs(testingT *testing.T, records []record, want ...string) {
	testingT.Helper()
	var ids []string
	for _, source := range records {
		ids = append(ids, source.ID)
	}
	if !reflect.DeepEqual(ids, want) {
		testingT.Fatalf("retrieved %v, want %v", ids, want)
	}
}
