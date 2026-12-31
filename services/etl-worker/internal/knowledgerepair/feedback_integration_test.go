package knowledgerepair

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
		Diagnosis: &Diagnosis{Disposition: "awaiting_publication", Summary: "Candidate found."},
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
	if err := store.Complete(ctx, third, FeedbackCompleted, result, &repair); err != nil {
		t.Fatal(err)
	}
	if item, err := store.Get(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); err != nil ||
		item.Status != FeedbackCompleted || item.RepairID != repair.ID || !json.Valid(item.Result) {
		t.Fatalf("completion: %+v, %v", item, err)
	}
	if saved, err := repairs.Get(ctx, snapshot.TenantID, repair.ID); err != nil || saved.Question != snapshot.Question ||
		saved.SpaceID != snapshot.SpaceID || saved.ApplicableScope != "factory" || saved.Status != "diagnosed" || saved.Diagnosis == nil {
		t.Fatalf("linked work order: %+v, %v", saved, err)
	}

	exhausted := snapshot
	exhausted.ID = uuid.NewString()
	if err := store.SaveSnapshot(ctx, exhausted); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Create(ctx, exhausted.TenantID, exhausted.Subject, exhausted.ID, "Wrong model"); err != nil {
		t.Fatal(err)
	}
	claim(1, 1)
	execute(`UPDATE knowledge_repair_feedback SET run_until=now()-interval '1 second' WHERE answer_id=$1`, exhausted.ID)
	if _, err := store.Claim(ctx, time.Minute, 1); !errors.Is(err, ErrNotFound) {
		t.Fatalf("reclaimed exhausted task: %v", err)
	}
	if item, err := store.Get(ctx, exhausted.TenantID, exhausted.Subject, exhausted.ID); err != nil ||
		item.Status != FeedbackFailed || item.RunID != "" || !json.Valid(item.Result) {
		t.Fatalf("exhausted task: %+v, %v", item, err)
	}

	execute(`UPDATE knowledge_repair_feedback SET created_at=now()-interval '2 minutes', expires_at=now()-interval '1 minute'
		WHERE answer_id=$1`, snapshot.ID)
	if _, err := store.GetSnapshot(ctx, snapshot.TenantID, snapshot.Subject, snapshot.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("found expired snapshot: %v", err)
	}
	if removed, err := store.PurgeExpired(ctx, 1); err != nil || removed != 1 {
		t.Fatalf("purged %d expired snapshot(s), error %v", removed, err)
	}
	if saved, err := repairs.Get(ctx, snapshot.TenantID, repair.ID); err != nil || saved.ApplicableScope != "factory" {
		t.Fatalf("purge removed linked repair scope: %+v, %v", saved, err)
	}
	if _, err := store.Get(ctx, exhausted.TenantID, exhausted.Subject, exhausted.ID); err != nil {
		t.Fatalf("purge removed live feedback: %v", err)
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
