package knowledgerepair

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"ai-etl-pipeline/internal/db"
	"ai-etl-pipeline/internal/migrations"
	"github.com/google/uuid"
)

func TestPostgresFeedbackOwnershipAndConcurrentClaims(t *testing.T) {
	_, store, ctx, snapshot := newFeedbackFixture(t)
	if _, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unsent feedback: %v", err)
	}
	if got, err := store.GetSnapshot(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); err != nil ||
		got.SpaceID != snapshot.SpaceID || got.Question != snapshot.Question {
		t.Fatalf("owner snapshot: %+v, %v", got, err)
	}
	for _, scope := range []struct{ tenant, subject string }{{"beta", snapshot.Subject}, {snapshot.TenantID, "other"}} {
		if _, err := store.GetSnapshot(ctx, scope.tenant, scope.subject, snapshot.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unowned snapshot in scope %+v: %v", scope, err)
		}
		if _, err := store.Create(ctx, scope.tenant, scope.subject, snapshot.ID, "Incorrect"); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unowned feedback in scope %+v: %v", scope, err)
		}
	}

	type outcome struct {
		item Feedback
		err  error
	}
	const concurrency = 6
	submissions := make(chan outcome, concurrency)
	for index := 0; index < concurrency; index++ {
		go func() {
			item, err := store.Create(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID, fmt.Sprintf("Comment %d", index))
			submissions <- outcome{item, err}
		}()
	}
	var comment string
	for index := 0; index < concurrency; index++ {
		submission := <-submissions
		if submission.err != nil || submission.item.Status != FeedbackPending || submission.item.Comment == "" {
			t.Fatalf("submission: %+v", submission)
		}
		if index == 0 {
			comment = submission.item.Comment
		}
		if submission.item.Comment != comment {
			t.Fatalf("duplicate submission replaced comment %q with %q", comment, submission.item.Comment)
		}
	}
	for _, scope := range []struct{ tenant, subject string }{{"beta", snapshot.Subject}, {snapshot.TenantID, "other"}} {
		if _, err := store.Get(ctx, scope.tenant, scope.subject, snapshot.ID); !errors.Is(err, ErrNotFound) {
			t.Fatalf("unowned feedback lookup in scope %+v: %v", scope, err)
		}
	}

	claims := make(chan outcome, concurrency)
	for index := 0; index < concurrency; index++ {
		go func() {
			item, err := store.Claim(ctx, time.Minute, 2)
			claims <- outcome{item, err}
		}()
	}
	var claimed int
	for index := 0; index < concurrency; index++ {
		claim := <-claims
		if errors.Is(claim.err, ErrNotFound) {
			continue
		}
		if claim.err != nil || claim.item.Snapshot.ID != snapshot.ID || claim.item.Status != FeedbackRunning ||
			claim.item.Attempts != 1 || claim.item.RunID == "" {
			t.Fatalf("claim: %+v", claim)
		}
		claimed++
	}
	if claimed != 1 {
		t.Fatalf("expected one competing claim, got %d", claimed)
	}
}

func TestPostgresFeedbackRetryAndCompletion(t *testing.T) {
	pool, store, ctx, snapshot := newFeedbackFixture(t)
	execute := func(statement string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, statement, args...); err != nil {
			t.Fatal(err)
		}
	}
	claim := func(attempt, maxAttempts int) Feedback {
		t.Helper()
		item, err := store.Claim(ctx, time.Minute, maxAttempts)
		if err != nil || item.Status != FeedbackRunning || item.Attempts != attempt {
			t.Fatalf("claim attempt %d: %+v, %v", attempt, item, err)
		}
		return item
	}
	if _, err := store.Create(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID, "Wrong model"); err != nil {
		t.Fatal(err)
	}
	first := claim(1, 3)
	if err := store.Retry(ctx, first, 3); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Claim(ctx, time.Minute, 3); !errors.Is(err, ErrNotFound) {
		t.Fatalf("feedback ignored the retry delay: %v", err)
	}
	if pending, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); err != nil ||
		pending.Status != FeedbackPending || pending.RunID != "" {
		t.Fatalf("released task: %+v, %v", pending, err)
	}
	execute(`UPDATE knowledge_repair_feedback SET ready_at=now()-interval '1 second' WHERE answer_id=$1`, snapshot.ID)
	second := claim(2, 3)
	execute(`UPDATE knowledge_repair_feedback SET run_until=now()-interval '1 second' WHERE answer_id=$1`, snapshot.ID)
	third := claim(3, 3)
	for _, stale := range []Feedback{first, second} {
		if err := store.Complete(ctx, stale, FeedbackCompleted, nil, nil); !errors.Is(err, ErrConflict) {
			t.Fatalf("completed stale attempt %d: %v", stale.Attempts, err)
		}
		if err := store.Retry(ctx, stale, 3); !errors.Is(err, ErrConflict) {
			t.Fatalf("retried stale attempt %d: %v", stale.Attempts, err)
		}
	}
	if err := store.Retry(ctx, third, 3); !errors.Is(err, ErrConflict) {
		t.Fatalf("retry beyond attempt limit: %v", err)
	}

	repairs := NewStore(pool)
	conflict, err := repairs.Create(ctx, snapshot.TenantID, Case{
		ID: uuid.NewString(), SpaceID: snapshot.SpaceID, Question: "Existing case",
	})
	if err != nil {
		t.Fatal(err)
	}
	repair := Case{
		ID: conflict.ID, SpaceID: snapshot.SpaceID, Question: "Should be ignored", Status: "diagnosed",
		Diagnosis:      &Diagnosis{Disposition: "awaiting_publication", Summary: "Candidate found."},
		FeedbackOrigin: &FeedbackOrigin{Issue: "Wrong model"},
	}
	result := json.RawMessage(`{"reason":"actionable"}`)
	if err := store.Complete(ctx, third, FeedbackCompleted, result, &repair); err == nil {
		t.Fatal("expected conflicting work order to fail")
	}
	if item, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); err != nil ||
		item.Status != FeedbackRunning || item.RunID != third.RunID || item.RepairID != "" {
		t.Fatalf("failed completion changed feedback: %+v, %v", item, err)
	}
	repair.ID = uuid.NewString()
	execute(`UPDATE knowledge_repair_feedback SET answer=$2, citations=$3 WHERE answer_id=$1`, snapshot.ID,
		json.RawMessage(`{"text":"Private original answer","original_citations":[{"doc_id":"manual-b","chunk_id":"manual-b_0001","document_version_id":"version-b","generation_id":"generation-b","file_name":"Private file name","content":"Private excerpt"}]}`),
		json.RawMessage(`[{"doc_id":"uncited-candidate","chunk_id":"uncited-candidate_0001"}]`))
	if err := store.Complete(ctx, third, FeedbackCompleted, result, &repair); err != nil {
		t.Fatal(err)
	}
	if item, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); err != nil ||
		item.Status != FeedbackCompleted || item.RepairID != repair.ID || !json.Valid(item.Result) {
		t.Fatalf("completion: %+v, %v", item, err)
	}
	saved, err := repairs.Get(ctx, snapshot.TenantID, repair.ID)
	if err != nil || saved.Question != snapshot.Question ||
		saved.SpaceID != snapshot.SpaceID || saved.ApplicableScope != "factory" || saved.Status != "diagnosed" || saved.Diagnosis == nil {
		t.Fatalf("linked work order: %+v, %v", saved, err)
	}
	if saved.FeedbackOrigin == nil || saved.FeedbackOrigin.AnswerID != snapshot.ID ||
		saved.FeedbackOrigin.Subject != snapshot.Subject || saved.FeedbackOrigin.Issue != "Wrong model" ||
		saved.FeedbackOrigin.Diagnosis == nil || saved.FeedbackOrigin.Diagnosis.Summary != "Candidate found." {
		t.Fatalf("linked work order origin: %+v", saved.FeedbackOrigin)
	}
	if origin := saved.FeedbackOrigin; origin.OriginalReviewable || origin.Original == nil || len(origin.Original.Citations) != 1 ||
		origin.Original.Citations[0] != (FeedbackCitationIdentity{"manual-b", "manual-b_0001", "version-b", "generation-b"}) {
		t.Fatalf("linked work order original: %+v", origin.Original)
	}
	if payload, err := json.Marshal(saved.FeedbackOrigin); err != nil || strings.Contains(string(payload), "Private") {
		t.Fatalf("case contains private snapshot content: %s, %v", payload, err)
	}

	live := snapshot
	live.ID = uuid.NewString()
	if err := store.SaveSnapshot(ctx, live); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, live.TenantID, live.Subject, live.ID, "Wrong model"); err != nil {
		t.Fatal(err)
	}
	execute(`UPDATE knowledge_repair_feedback SET created_at=now()-interval '2 minutes', expires_at=now()-interval '1 minute'
		WHERE answer_id=$1`, snapshot.ID)
	if removed, err := store.PurgeExpired(ctx, 1); err != nil || removed != 0 {
		t.Fatalf("removed feedback before the linked case closed: %d, %v", removed, err)
	}
	if tracked, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); err != nil ||
		tracked.RepairID != repair.ID || tracked.Snapshot.Question != snapshot.Question ||
		string(tracked.Snapshot.Answer) != "null" || string(tracked.Snapshot.Citations) != "[]" || tracked.Comment != "" || tracked.Result != nil {
		t.Fatalf("expired snapshot did not retain only tracking data: %+v, %v", tracked, err)
	}
	noChange := Triage{ID: uuid.NewString(), Action: ActionNoChange, Note: "The original procedure is accurate."}
	if _, _, err := repairs.SaveTriage(ctx, snapshot.TenantID, repair.ID, saved.UpdatedAt, noChange); !errors.Is(err, ErrOriginalUnavailable) {
		t.Fatalf("accepted no-change triage without reviewable original: %v", err)
	}
	execute(`UPDATE knowledge_repairs SET triage=$2, feedback_origin=feedback_origin-'original_reviewable' WHERE id=$1`, repair.ID, noChange)
	if _, _, err := repairs.Close(ctx, snapshot.TenantID, repair.ID, noChange.ID, "", noChange.Note); !errors.Is(err, ErrOriginalUnavailable) {
		t.Fatalf("closed a migrated open case without original evidence: %v", err)
	}
	triage := Triage{ID: uuid.NewString(), Action: ActionNotDetermined, Note: "The original answer is unavailable for review."}
	if _, changed, err := repairs.SaveTriage(ctx, snapshot.TenantID, repair.ID, saved.UpdatedAt, triage); err != nil || !changed {
		t.Fatalf("record evidence gap: changed %v, error %v", changed, err)
	}
	if closed, changed, err := repairs.Close(ctx, snapshot.TenantID, repair.ID, triage.ID, "", triage.Note); err != nil || !changed ||
		closed.Resolution == nil || closed.Resolution.Outcome != ActionNotDetermined {
		t.Fatalf("close with insufficient evidence: %+v, changed %v, error %v", closed, changed, err)
	}
	if history, err := store.List(ctx, snapshot.TenantID, snapshot.Subject, nil, 10); err != nil ||
		len(history) != 2 || history[1].Snapshot.ID != snapshot.ID || history[1].Status != "resolved" {
		t.Fatalf("closed case history: %+v, %v", history, err)
	}
	execute(`UPDATE knowledge_repairs SET updated_at=now()-interval '721 hours' WHERE id=$1`, repair.ID)
	if _, err := store.GetSnapshot(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("found expired tracking record: %v", err)
	}
	if removed, err := store.PurgeExpired(ctx, 1); err != nil || removed != 1 {
		t.Fatalf("purged %d expired snapshot(s), error %v", removed, err)
	}
	if saved, err := repairs.Get(ctx, snapshot.TenantID, repair.ID); err != nil || saved.ApplicableScope != "factory" ||
		saved.FeedbackOrigin == nil || saved.FeedbackOrigin.Issue != "Wrong model" {
		t.Fatalf("purge removed linked repair data: %+v, %v", saved, err)
	}
	if _, err := store.Get(ctx, live.TenantID, live.Subject, live.ID); err != nil {
		t.Fatalf("purge removed live feedback: %v", err)
	}
}

func TestPostgresFeedbackNoChangeWithOriginalRefusal(t *testing.T) {
	pool, feedback, ctx, snapshot := newFeedbackFixture(t)
	if _, err := pool.Exec(ctx, `UPDATE knowledge_repair_feedback SET answer=$2 WHERE answer_id=$1`, snapshot.ID,
		json.RawMessage(`{"text":"Original refusal","refusal_reason":"no_evidence"}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := feedback.Create(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID, "Why did this refuse?"); err != nil {
		t.Fatal(err)
	}
	item, err := feedback.Claim(ctx, time.Minute, 2)
	if err != nil {
		t.Fatal(err)
	}
	repair := Case{ID: uuid.NewString(), Status: "open"}
	if err := feedback.Complete(ctx, item, FeedbackCompleted, nil, &repair); err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool)
	saved, err := store.Get(ctx, snapshot.TenantID, repair.ID)
	if err != nil || saved.FeedbackOrigin == nil || !saved.FeedbackOrigin.OriginalReviewable ||
		saved.FeedbackOrigin.Original == nil || saved.FeedbackOrigin.Original.RefusalReason != "no_evidence" {
		t.Fatalf("refusal origin: %+v, %v", saved.FeedbackOrigin, err)
	}
	triage := Triage{ID: uuid.NewString(), Action: ActionNoChange, Note: "No applicable document supported an answer."}
	if _, changed, err := store.SaveTriage(ctx, snapshot.TenantID, repair.ID, saved.UpdatedAt, triage); err != nil || !changed {
		t.Fatalf("record refusal disposition: changed %v, error %v", changed, err)
	}
	if closed, changed, err := store.Close(ctx, snapshot.TenantID, repair.ID, triage.ID, "", triage.Note); err != nil || !changed ||
		closed.Resolution == nil || closed.Resolution.Outcome != ActionNoChange {
		t.Fatalf("close refusal: %+v, changed %v, error %v", closed, changed, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE knowledge_repairs SET feedback_origin=feedback_origin-'original_reviewable'-'original' WHERE id=$1`, repair.ID); err != nil {
		t.Fatal(err)
	}
	if closed, changed, err := store.Close(ctx, snapshot.TenantID, repair.ID, triage.ID, "", triage.Note); err != nil || changed ||
		closed.Resolution == nil || closed.Resolution.Outcome != ActionNoChange {
		t.Fatalf("replay previously closed migrated case: %+v, changed %v, error %v", closed, changed, err)
	}
}

func TestPostgresFeedbackOriginalCitationsMigration(t *testing.T) {
	pool, _, ctx, snapshot := newFeedbackFixture(t)
	withRefs, withRefusal := uuid.NewString(), uuid.NewString()
	if _, err := pool.Exec(ctx, `INSERT INTO knowledge_repairs (tenant_id,id,space_id,question,status,feedback_origin)
		VALUES ($1,$2,$4,'Historical question','diagnosed',
			'{"role":"user","issue":"Preserve","original_reviewable":false,"original":{"citations":[{"doc_id":"retrieved-not-cited"}]}}'),
		($1,$3,$4,'Historical refusal','diagnosed',
			'{"role":"user","original_reviewable":true,"original":{"refusal_reason":"no_evidence","citations":[{"doc_id":"retrieved-not-cited"}]}}')`,
		snapshot.TenantID, withRefs, withRefusal, snapshot.SpaceID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM schema_migrations WHERE version='0037_knowledge_repair_original_citations.up.sql'`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	store := NewStore(pool)
	answer, err := store.Get(ctx, snapshot.TenantID, withRefs)
	if err != nil || answer.FeedbackOrigin == nil || answer.FeedbackOrigin.Issue != "Preserve" ||
		answer.FeedbackOrigin.Original != nil || answer.FeedbackOrigin.OriginalReviewable {
		t.Fatalf("migrated original answer: %+v, %v", answer.FeedbackOrigin, err)
	}
	refused, err := store.Get(ctx, snapshot.TenantID, withRefusal)
	if err != nil || refused.FeedbackOrigin == nil || refused.FeedbackOrigin.Original == nil ||
		refused.FeedbackOrigin.Original.RefusalReason != "no_evidence" || len(refused.FeedbackOrigin.Original.Citations) != 0 ||
		!refused.FeedbackOrigin.OriginalReviewable {
		t.Fatalf("migrated refusal: %+v, %v", refused.FeedbackOrigin, err)
	}
}

func TestPostgresFeedbackRecoversFinalAttemptLease(t *testing.T) {
	for _, space := range []string{"policies", "user-uploads"} {
		t.Run(space, func(t *testing.T) {
			pool, store, ctx, snapshot := newFeedbackFixture(t)
			if space == "user-uploads" {
				if _, err := pool.Exec(ctx, `INSERT INTO knowledge_spaces (tenant_id,id,name)
					VALUES ($1,$2,'Personal') ON CONFLICT (tenant_id,id) DO NOTHING`, snapshot.TenantID, space); err != nil {
					t.Fatal(err)
				}
				snapshot.ID = uuid.NewString()
				snapshot.SpaceID = space
				if err := store.SaveSnapshot(ctx, snapshot); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := store.Create(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID, "Wrong model"); err != nil {
				t.Fatal(err)
			}
			const maxAttempts = 1
			initial, err := store.Claim(ctx, time.Minute, maxAttempts)
			if err != nil || initial.Attempts != maxAttempts || initial.RecoveryOnly {
				t.Fatalf("final model attempt: %+v, %v", initial, err)
			}
			item := initial
			for range 2 {
				if _, err := pool.Exec(ctx, `UPDATE knowledge_repair_feedback SET run_until=now()-interval '1 second'
					WHERE tenant_id=$1 AND answer_id=$2`, snapshot.TenantID, snapshot.ID); err != nil {
					t.Fatal(err)
				}
				recovered, err := store.Claim(ctx, time.Minute, maxAttempts)
				if err != nil || !recovered.RecoveryOnly || recovered.Attempts != maxAttempts || recovered.RunID == item.RunID {
					t.Fatalf("recover exhausted lease: %+v, %v", recovered, err)
				}
				if _, err := store.Claim(ctx, time.Minute, maxAttempts); !errors.Is(err, ErrNotFound) {
					t.Fatalf("recovery lease claimed twice: %v", err)
				}
				if err := store.Complete(ctx, item, FeedbackCompleted, nil, nil); !errors.Is(err, ErrConflict) {
					t.Fatalf("stale worker wrote after lease recovery: %v", err)
				}
				item = recovered
			}
			var repair *Case
			if space == "policies" {
				repair = &Case{ID: uuid.NewString(), SpaceID: space, Status: "diagnosis_failed",
					FeedbackOrigin: &FeedbackOrigin{Issue: item.Comment}}
			}
			if err := store.Complete(ctx, item, FeedbackFailed, json.RawMessage(`{"reason":"retry_exhausted"}`), repair); err != nil {
				t.Fatal(err)
			}
			saved, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID)
			if err != nil || saved.Status != FeedbackFailed || saved.RunID != "" || saved.Attempts != maxAttempts {
				t.Fatalf("persisted failure: %+v, %v", saved, err)
			}
			if repair == nil {
				if saved.RepairID != "" {
					t.Fatalf("private feedback appears in the repair queue: %q", saved.RepairID)
				}
			} else {
				workOrder, err := NewStore(pool).Get(ctx, snapshot.TenantID, saved.RepairID)
				if err != nil || workOrder.ID != repair.ID || workOrder.Status != "diagnosis_failed" ||
					workOrder.FeedbackOrigin == nil || workOrder.FeedbackOrigin.AnswerID != snapshot.ID {
					t.Fatalf("persisted work order: %+v, %v", workOrder, err)
				}
			}
			if _, err := store.Claim(ctx, time.Minute, maxAttempts); !errors.Is(err, ErrNotFound) {
				t.Fatalf("completed recovery was reclaimed: %v", err)
			}
		})
	}
}

func TestPostgresFeedbackHistoryOwnerAndCursor(t *testing.T) {
	pool, store, ctx, snapshot := newFeedbackFixture(t)
	const lowerID = "10000000-0000-4000-8000-000000000001"
	const upperID = "10000000-0000-4000-8000-000000000002"
	for _, scope := range []struct{ id, tenant, subject string }{
		{lowerID, snapshot.TenantID, snapshot.Subject},
		{upperID, snapshot.TenantID, snapshot.Subject},
		{uuid.NewString(), snapshot.TenantID, "someone-else"},
		{uuid.NewString(), "beta", snapshot.Subject},
	} {
		entry := snapshot
		entry.ID, entry.TenantID, entry.Subject = scope.id, scope.tenant, scope.subject
		if err := store.SaveSnapshot(ctx, entry); err != nil {
			t.Fatal(err)
		}
		if _, err := store.Create(ctx, scope.tenant, scope.subject, scope.id, ""); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `UPDATE knowledge_repair_feedback SET feedback_created_at=now() WHERE status IS NOT NULL`); err != nil {
		t.Fatal(err)
	}
	first, err := store.List(ctx, snapshot.TenantID, snapshot.Subject, nil, 1)
	if err != nil || len(first) != 1 || first[0].Snapshot.ID != upperID || first[0].Status != "queued" {
		t.Fatalf("first page: %+v, %v", first, err)
	}
	before := FeedbackHistoryCursor{SubmittedAt: first[0].SubmittedAt, AnswerID: upperID}
	second, err := store.List(ctx, snapshot.TenantID, snapshot.Subject, &before, 5)
	if err != nil || len(second) != 1 || second[0].Snapshot.ID != lowerID || !second[0].SubmittedAt.Equal(first[0].SubmittedAt) {
		t.Fatalf("second page: %+v, %v", second, err)
	}
}

func TestPostgresRepairScopeMigrationBackfillsExistingFeedback(t *testing.T) {
	pool, feedback, ctx, snapshot := newFeedbackFixture(t)
	if _, err := feedback.Create(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID, "Wrong scope"); err != nil {
		t.Fatal(err)
	}
	item, err := feedback.Claim(ctx, time.Minute, 2)
	if err != nil {
		t.Fatal(err)
	}
	repair := Case{ID: uuid.NewString(), Status: "diagnosed"}
	if err := feedback.Complete(ctx, item, FeedbackCompleted, nil, &repair); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE knowledge_repairs SET status='verified',
		verification='{"verified_at":"2026-01-01T12:34:56Z"}' WHERE tenant_id=$1 AND id=$2`, snapshot.TenantID, repair.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `ALTER TABLE knowledge_repairs DROP COLUMN applicable_scope;
		DELETE FROM schema_migrations WHERE version='0035_knowledge_repair_applicable_scope.up.sql'`); err != nil {
		t.Fatal(err)
	}
	if err := migrations.Up(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if saved, err := NewStore(pool).Get(ctx, snapshot.TenantID, repair.ID); err != nil || saved.ApplicableScope != "factory" ||
		saved.Status != "verification_failed" || saved.Verification != nil || saved.Error == "" {
		t.Fatalf("migrated scoped repair: %+v, %v", saved, err)
	}
}

func TestPostgresFeedbackRejectsWritesBlockedPastLease(t *testing.T) {
	for _, operation := range []string{"complete", "retry"} {
		t.Run(operation, func(t *testing.T) {
			pool, store, ctx, snapshot := newFeedbackFixture(t)
			if _, err := store.Create(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID, "Wrong model"); err != nil {
				t.Fatal(err)
			}
			const maxAttempts = 2
			item, err := store.Claim(ctx, 2*time.Second, maxAttempts)
			if err != nil {
				t.Fatal(err)
			}
			blocker, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = blocker.Rollback(ctx) }()
			var deadline time.Time
			var blockerPID int
			if err := blocker.QueryRow(ctx, `SELECT run_until, pg_backend_pid() FROM knowledge_repair_feedback
				WHERE tenant_id=$1 AND answer_id=$2 FOR UPDATE`, snapshot.TenantID, snapshot.ID).Scan(&deadline, &blockerPID); err != nil {
				t.Fatal(err)
			}

			done := make(chan error, 1)
			go func() {
				if operation == "complete" {
					done <- store.Complete(ctx, item, FeedbackCompleted, nil, nil)
					return
				}
				done <- store.Retry(ctx, item, maxAttempts)
			}()
			poll := time.NewTicker(10 * time.Millisecond)
			defer poll.Stop()
			for blocked := false; !blocked; {
				if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
					WHERE $1=ANY(pg_blocking_pids(pid)))`, blockerPID).Scan(&blocked); err != nil {
					t.Fatal(err)
				}
				if !blocked {
					select {
					case result := <-done:
						t.Fatalf("%s did not wait for the row lock: %v", operation, result)
					case <-poll.C:
					case <-ctx.Done():
						t.Fatal(ctx.Err())
					}
				}
			}
			if _, err := blocker.Exec(ctx, `SELECT pg_sleep_until($1)`, deadline.Add(time.Millisecond)); err != nil {
				t.Fatal(err)
			}
			if err := blocker.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; !errors.Is(err, ErrConflict) {
				t.Fatalf("%s after lease expiry: %v", operation, err)
			}
			claimed, err := store.Claim(ctx, time.Minute, maxAttempts)
			if err != nil || claimed.RunID == item.RunID || claimed.Attempts != 2 {
				t.Fatalf("recover expired lease: %+v, %v", claimed, err)
			}
		})
	}
}

func newFeedbackFixture(t *testing.T) (*db.Pool, *FeedbackStore, context.Context, AnswerSnapshot) {
	t.Helper()
	pool := repairIntegrationPool(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	if _, err := pool.Exec(ctx, `INSERT INTO tenants (id) VALUES ('alpha'),('beta');
		INSERT INTO knowledge_spaces (tenant_id,id,name) VALUES ('alpha','policies','Policies'),('beta','policies','Policies');`); err != nil {
		t.Fatal(err)
	}
	store := NewFeedbackStore(pool)
	now := time.Now()
	snapshot := AnswerSnapshot{
		ID: uuid.NewString(), TenantID: "alpha", Subject: "reader", SpaceID: "policies", Question: "What is the limit?",
		Answer: json.RawMessage(`"Ten days."`), Citations: json.RawMessage(`[]`), Authorization: json.RawMessage(`{"applicable_scope":"factory"}`),
		CreatedAt: now, ExpiresAt: now.Add(time.Hour),
	}
	if err := store.SaveSnapshot(ctx, snapshot); err != nil {
		t.Fatal(err)
	}
	return pool, store, ctx, snapshot
}
