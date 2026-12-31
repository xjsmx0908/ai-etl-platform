package knowledgerepair

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"ai-etl-pipeline/internal/db"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

const (
	MaxFeedbackCommentBytes = 4 * 1024
	MaxAnswerSnapshotBytes  = 256 * 1024
	MaxAnswerSnapshotAge    = 30 * 24 * time.Hour
)

var ErrInvalidFeedback = errors.New("invalid knowledge repair feedback")

type AnswerSnapshot struct {
	ID, TenantID, Subject, SpaceID, Question string
	Answer, Citations, Authorization         json.RawMessage
	CreatedAt, ExpiresAt                     time.Time
}

type FeedbackStatus string

const (
	FeedbackPending   FeedbackStatus = "pending"
	FeedbackRunning   FeedbackStatus = "running"
	FeedbackCompleted FeedbackStatus = "completed"
	FeedbackFailed    FeedbackStatus = "failed"
)

type Feedback struct {
	Snapshot             AnswerSnapshot
	Comment              string
	Status               FeedbackStatus
	Result               json.RawMessage
	RepairID, RunID      string
	Attempts             int
	CreatedAt, UpdatedAt time.Time
}

type FeedbackStore struct {
	pool db.Querier
}

func NewFeedbackStore(pool db.Querier) *FeedbackStore {
	return &FeedbackStore{pool: pool}
}

func (store *FeedbackStore) SaveSnapshot(ctx context.Context, snapshot AnswerSnapshot) error {
	if snapshot.CreatedAt.IsZero() {
		snapshot.CreatedAt = time.Now()
	}
	if _, err := uuid.Parse(snapshot.ID); err != nil {
		return ErrInvalidFeedback
	}
	if snapshot.TenantID == "" || snapshot.Subject == "" || snapshot.SpaceID == "" || snapshot.Question == "" ||
		!snapshot.ExpiresAt.After(snapshot.CreatedAt) || snapshot.ExpiresAt.Sub(snapshot.CreatedAt) > MaxAnswerSnapshotAge ||
		len(snapshot.Question)+len(snapshot.Answer)+len(snapshot.Citations)+len(snapshot.Authorization) > MaxAnswerSnapshotBytes ||
		!json.Valid(snapshot.Answer) || !json.Valid(snapshot.Citations) || !json.Valid(snapshot.Authorization) {
		return ErrInvalidFeedback
	}
	_, err := store.pool.Exec(ctx, `INSERT INTO knowledge_repair_feedback
		(tenant_id, answer_id, subject, space_id, question, answer, citations, authorization_snapshot, created_at, expires_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, snapshot.TenantID, snapshot.ID, snapshot.Subject,
		snapshot.SpaceID, snapshot.Question, snapshot.Answer, snapshot.Citations, snapshot.Authorization,
		snapshot.CreatedAt, snapshot.ExpiresAt)
	return err
}

const snapshotColumns = `f.answer_id::text, f.tenant_id, f.subject, f.space_id, f.question,
	f.answer, f.citations, f.authorization_snapshot, f.created_at, f.expires_at`

const feedbackColumns = snapshotColumns + `, f.comment, f.status, f.result,
	COALESCE(f.repair_id::text,''), COALESCE(f.run_id::text,''), f.attempts,
	f.feedback_created_at, f.updated_at`

const lockFeedbackRun = `WITH locked AS MATERIALIZED (
	SELECT tenant_id, answer_id, run_until, expires_at FROM knowledge_repair_feedback
	WHERE tenant_id=$1 AND subject=$2 AND answer_id=$3 AND run_id=$4 AND status='running'
	FOR UPDATE
)`

func scanFeedback(row pgx.Row) (Feedback, error) {
	var item Feedback
	snapshot := &item.Snapshot
	err := row.Scan(&snapshot.ID, &snapshot.TenantID, &snapshot.Subject, &snapshot.SpaceID, &snapshot.Question,
		&snapshot.Answer, &snapshot.Citations, &snapshot.Authorization, &snapshot.CreatedAt, &snapshot.ExpiresAt,
		&item.Comment, &item.Status, &item.Result, &item.RepairID, &item.RunID, &item.Attempts, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return item, err
}

func (store *FeedbackStore) Create(ctx context.Context, tenantID, subject, answerID, comment string) (Feedback, error) {
	if _, err := uuid.Parse(answerID); err != nil {
		return Feedback{}, ErrNotFound
	}
	if len(comment) > MaxFeedbackCommentBytes {
		return Feedback{}, ErrInvalidFeedback
	}
	item, err := scanFeedback(store.pool.QueryRow(ctx, `UPDATE knowledge_repair_feedback f
		SET status='pending', comment=$4, ready_at=now(), feedback_created_at=now(), updated_at=now()
		WHERE f.tenant_id=$1 AND f.subject=$2 AND f.answer_id=$3 AND f.expires_at>now() AND f.status IS NULL
		RETURNING `+feedbackColumns, tenantID, subject, answerID, comment))
	if errors.Is(err, ErrNotFound) {
		return store.Get(ctx, tenantID, subject, answerID)
	}
	return item, err
}

func (store *FeedbackStore) GetSnapshot(ctx context.Context, tenantID, subject, answerID string) (AnswerSnapshot, error) {
	var snapshot AnswerSnapshot
	if _, err := uuid.Parse(answerID); err != nil {
		return snapshot, ErrNotFound
	}
	err := store.pool.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM knowledge_repair_feedback f
		WHERE f.tenant_id=$1 AND f.subject=$2 AND f.answer_id=$3 AND f.expires_at>now()`,
		tenantID, subject, answerID).Scan(&snapshot.ID, &snapshot.TenantID, &snapshot.Subject, &snapshot.SpaceID,
		&snapshot.Question, &snapshot.Answer, &snapshot.Citations, &snapshot.Authorization, &snapshot.CreatedAt, &snapshot.ExpiresAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return snapshot, err
}

func (store *FeedbackStore) Get(ctx context.Context, tenantID, subject, answerID string) (Feedback, error) {
	if _, err := uuid.Parse(answerID); err != nil {
		return Feedback{}, ErrNotFound
	}
	return scanFeedback(store.pool.QueryRow(ctx, `SELECT `+feedbackColumns+` FROM knowledge_repair_feedback f
		WHERE f.tenant_id=$1 AND f.subject=$2 AND f.answer_id=$3 AND f.expires_at>now() AND f.status IS NOT NULL`,
		tenantID, subject, answerID))
}

func (store *FeedbackStore) Claim(ctx context.Context, lease time.Duration, maxAttempts int) (Feedback, error) {
	if lease < time.Microsecond || maxAttempts < 1 {
		return Feedback{}, ErrInvalidFeedback
	}
	return scanFeedback(store.pool.QueryRow(ctx, `WITH exhausted AS (
		SELECT tenant_id, answer_id FROM knowledge_repair_feedback
		WHERE expires_at>now() AND attempts >= $1
		AND ((status='pending' AND ready_at<=now()) OR (status='running' AND run_until<=now()))
		ORDER BY feedback_created_at, tenant_id, answer_id FOR UPDATE SKIP LOCKED LIMIT 16
	), failed AS (
		UPDATE knowledge_repair_feedback f SET status='failed', ready_at=NULL, run_id=NULL, run_until=NULL, updated_at=now(),
			result='{"reason":"retry_exhausted"}'::jsonb
		FROM exhausted e WHERE (f.tenant_id,f.answer_id)=(e.tenant_id,e.answer_id)
	), candidate AS (
		SELECT tenant_id, answer_id FROM knowledge_repair_feedback
		WHERE expires_at>now() AND attempts < $1
		AND ((status='pending' AND ready_at<=now()) OR (status='running' AND run_until<=now()))
		ORDER BY feedback_created_at, tenant_id, answer_id FOR UPDATE SKIP LOCKED LIMIT 1
	)
	UPDATE knowledge_repair_feedback f SET status='running', ready_at=NULL, attempts=f.attempts+1,
		run_id=$2, run_until=now()+$3::bigint*interval '1 microsecond', updated_at=now()
	FROM candidate c WHERE (f.tenant_id,f.answer_id)=(c.tenant_id,c.answer_id)
	RETURNING `+feedbackColumns, maxAttempts, uuid.NewString(), lease.Microseconds()))
}

func (store *FeedbackStore) Retry(ctx context.Context, item Feedback, maxAttempts int) error {
	if maxAttempts < 1 {
		return ErrInvalidFeedback
	}
	tag, err := store.pool.Exec(ctx, lockFeedbackRun+`
		UPDATE knowledge_repair_feedback f
		SET status='pending', ready_at=clock_timestamp()+interval '5 seconds', run_id=NULL, run_until=NULL,
			updated_at=clock_timestamp()
		FROM locked WHERE (f.tenant_id,f.answer_id)=(locked.tenant_id,locked.answer_id)
		AND locked.run_until>clock_timestamp() AND locked.expires_at>clock_timestamp() AND f.attempts<$5`,
		item.Snapshot.TenantID, item.Snapshot.Subject, item.Snapshot.ID, item.RunID, maxAttempts)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrConflict
	}
	return err
}

func (store *FeedbackStore) Complete(ctx context.Context, item Feedback, status FeedbackStatus, result json.RawMessage, repair *Case) error {
	if (status != FeedbackCompleted && status != FeedbackFailed) ||
		(len(result) != 0 && (!json.Valid(result) || len(result) > MaxAnswerSnapshotBytes)) {
		return ErrInvalidFeedback
	}
	if repair == nil {
		_, _, _, err := completeFeedback(ctx, store.pool, item, status, result, nil)
		return err
	}
	if _, err := uuid.Parse(repair.ID); err != nil {
		return ErrInvalidFeedback
	}
	if repair.Status != "open" && repair.Status != "diagnosed" && repair.Status != "diagnosis_failed" {
		return ErrInvalidFeedback
	}
	tx, err := store.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	spaceID, question, applicableScope, err := completeFeedback(ctx, tx, item, status, result, repair.ID)
	if err != nil {
		return err
	}
	if repair.SpaceID != "" && repair.SpaceID != spaceID {
		return ErrInvalidFeedback
	}
	if _, err := tx.Exec(ctx, `INSERT INTO knowledge_repairs
		(tenant_id, id, space_id, question, applicable_scope, expected_answer, status, diagnosis, evidence, error)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10)`, item.Snapshot.TenantID, repair.ID, spaceID, question, applicableScope,
		repair.ExpectedAnswer, repair.Status, repair.Diagnosis, repair.Evidence, repair.Error); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func completeFeedback(ctx context.Context, conn db.Querier, item Feedback, status FeedbackStatus, result json.RawMessage, repairID any) (string, string, string, error) {
	var spaceID, question, applicableScope string
	err := conn.QueryRow(ctx, lockFeedbackRun+`
		UPDATE knowledge_repair_feedback f
		SET status=$5, result=$6, repair_id=$7, run_id=NULL, run_until=NULL, updated_at=clock_timestamp()
		FROM locked WHERE (f.tenant_id,f.answer_id)=(locked.tenant_id,locked.answer_id)
		AND locked.run_until>clock_timestamp() AND locked.expires_at>clock_timestamp()
		RETURNING f.space_id, f.question, COALESCE(f.authorization_snapshot->>'applicable_scope','')`,
		item.Snapshot.TenantID, item.Snapshot.Subject, item.Snapshot.ID, item.RunID, status, result, repairID).Scan(&spaceID, &question, &applicableScope)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrConflict
	}
	return spaceID, question, applicableScope, err
}

func (store *FeedbackStore) PurgeExpired(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 1000 {
		return 0, ErrInvalidFeedback
	}
	result, err := store.pool.Exec(ctx, `WITH expired AS (
		SELECT tenant_id, answer_id FROM knowledge_repair_feedback WHERE expires_at<=now()
		ORDER BY expires_at, tenant_id, answer_id FOR UPDATE SKIP LOCKED LIMIT $1
	)
	DELETE FROM knowledge_repair_feedback f USING expired e WHERE (f.tenant_id,f.answer_id)=(e.tenant_id,e.answer_id)`, limit)
	return result.RowsAffected(), err
}
