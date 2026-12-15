package main

import (
	"encoding/json"
	"sort"
	"strings"
	"unicode"
)

const (
	lookupLimit   = 2
	evidenceLimit = 6
)

type evidence struct {
	visible map[string]record
	seen    []record
	seenIDs map[string]bool
}

func newEvidence(records []record) *evidence {
	db := &evidence{visible: make(map[string]record), seenIDs: make(map[string]bool)}
	for _, source := range records {
		if source.Accessible {
			db.visible[strings.ToLower(source.ID)] = source
		}
	}
	for key, source := range db.visible {
		refs := source.Refs
		source.Refs = nil
		for _, ref := range refs {
			if target, available := db.visible[strings.ToLower(ref)]; available {
				source.Refs = append(source.Refs, target.ID)
			}
		}
		db.visible[key] = source
	}
	return db
}

func ticketQuery(ticket json.RawMessage) string {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(ticket, &fields); err != nil {
		return ""
	}
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	var values []string
	for _, key := range keys {
		var value string
		if json.Unmarshal(fields[key], &value) == nil && value != "" {
			values = append(values, value)
		}
	}
	return strings.Join(values, " ")
}

func (db *evidence) search(query string) []record {
	return db.take(db.rank(query), lookupLimit)
}

func (db *evidence) read(ids string) []record {
	refs := strings.FieldsFunc(ids, func(char rune) bool {
		return char == ',' || unicode.IsSpace(char)
	})
	return db.take(refs, lookupLimit)
}

func (db *evidence) fixedFollowups(ticket json.RawMessage, seeds []record) {
	var candidates []string
	query := []string{ticketQuery(ticket)}
	for _, seed := range seeds {
		candidates = append(candidates, seed.Refs...)
		query = append(query, seed.Title)
	}
	candidates = append(candidates, db.rank(strings.Join(query, " "))...)
	db.take(candidates, evidenceLimit-lookupLimit)
}

func (db *evidence) twoHopFollowups(ticket json.RawMessage, seeds []record) {
	frontier := seeds
	for range 2 {
		start := len(db.seen)
		for _, source := range frontier {
			db.take(source.Refs, evidenceLimit)
		}
		frontier = db.seen[start:]
	}
	db.fixedFollowups(ticket, seeds)
}

func (db *evidence) take(ids []string, limit int) []record {
	found := make([]record, 0)
	limit = min(limit, evidenceLimit-len(db.seen))
	for _, id := range ids {
		if len(found) >= limit {
			break
		}
		key := strings.ToLower(id)
		source, available := db.visible[key]
		if available && !db.seenIDs[key] {
			found = append(found, source)
			db.seenIDs[key] = true
		}
	}
	db.seen = append(db.seen, found...)
	return found
}

func (db *evidence) rank(query string) []string {
	queryTerms := termSet(query)
	type hit struct {
		id    string
		score int
	}
	hits := make([]hit, 0, len(db.visible))
	for key, source := range db.visible {
		if db.seenIDs[key] {
			continue
		}
		score := 4*overlap(queryTerms, termSet(source.ID)) +
			3*overlap(queryTerms, termSet(source.Title)) +
			overlap(queryTerms, termSet(source.Body))
		if score > 0 {
			hits = append(hits, hit{id: source.ID, score: score})
		}
	}
	sort.Slice(hits, func(first, second int) bool {
		if hits[first].score != hits[second].score {
			return hits[first].score > hits[second].score
		}
		return hits[first].id < hits[second].id
	})
	ids := make([]string, 0, len(hits))
	for _, candidate := range hits {
		ids = append(ids, candidate.id)
	}
	return ids
}

func termSet(text string) map[string]bool {
	terms := make(map[string]bool)
	for _, term := range strings.FieldsFunc(strings.ToLower(text), func(char rune) bool {
		return !unicode.IsLetter(char) && !unicode.IsDigit(char)
	}) {
		switch term {
		case "a", "an", "and", "at", "for", "in", "is", "of", "on", "or", "the", "to", "was", "with":
			continue
		}
		terms[term] = true
	}
	return terms
}

func overlap(query, candidate map[string]bool) int {
	var total int
	for term := range candidate {
		if query[term] {
			total++
		}
	}
	return total
}
