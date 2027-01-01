package knowledgerepair

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"ai-etl-pipeline/internal/db"
	"ai-etl-pipeline/internal/query"
	"ai-etl-pipeline/internal/releasecenter"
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
	RecoveryOnly         bool
	CreatedAt, UpdatedAt time.Time
}

type FeedbackHistoryEntry struct {
	Snapshot     AnswerSnapshot
	Status       string
	ReviewQueued bool
	SubmittedAt  time.Time
}

type FeedbackHistoryCursor struct {
	SubmittedAt time.Time
	AnswerID    string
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

const linkedFeedbackRepair = ` LEFT JOIN knowledge_repairs repair
	ON (repair.tenant_id,repair.id)=(f.tenant_id,f.repair_id) `

const feedbackTrackingExpiry = `(CASE WHEN repair.status='closed' THEN repair.updated_at+interval '720 hours'
	WHEN repair.id IS NOT NULL THEN 'infinity'::timestamptz ELSE f.expires_at END)`

const lockFeedbackRun = `WITH locked AS MATERIALIZED (
	SELECT tenant_id, answer_id, run_until, expires_at FROM knowledge_repair_feedback
	WHERE tenant_id=$1 AND subject=$2 AND answer_id=$3 AND run_id=$4 AND status='running'
	FOR UPDATE
)`

func scanFeedback(row pgx.Row, withRecoveryFlag bool) (Feedback, error) {
	var item Feedback
	snapshot := &item.Snapshot
	fields := []any{&snapshot.ID, &snapshot.TenantID, &snapshot.Subject, &snapshot.SpaceID, &snapshot.Question,
		&snapshot.Answer, &snapshot.Citations, &snapshot.Authorization, &snapshot.CreatedAt, &snapshot.ExpiresAt,
		&item.Comment, &item.Status, &item.Result, &item.RepairID, &item.RunID, &item.Attempts, &item.CreatedAt, &item.UpdatedAt}
	if withRecoveryFlag {
		fields = append(fields, &item.RecoveryOnly)
	}
	err := row.Scan(fields...)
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
		SET status='pending', comment=$4, ready_at=now(), feedback_created_at=now(), updated_at=now(),
			expires_at=created_at+interval '720 hours'
		WHERE f.tenant_id=$1 AND f.subject=$2 AND f.answer_id=$3 AND f.expires_at>now() AND f.status IS NULL
		RETURNING `+feedbackColumns, tenantID, subject, answerID, comment), false)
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
	err := store.pool.QueryRow(ctx, `SELECT `+snapshotColumns+` FROM knowledge_repair_feedback f`+linkedFeedbackRepair+`
		WHERE f.tenant_id=$1 AND f.subject=$2 AND f.answer_id=$3 AND `+feedbackTrackingExpiry+`>now()`,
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
	return scanFeedback(store.pool.QueryRow(ctx, `SELECT `+feedbackColumns+` FROM knowledge_repair_feedback f`+linkedFeedbackRepair+`
		WHERE f.tenant_id=$1 AND f.subject=$2 AND f.answer_id=$3 AND `+feedbackTrackingExpiry+`>now() AND f.status IS NOT NULL`,
		tenantID, subject, answerID), false)
}

func (store *FeedbackStore) List(ctx context.Context, tenantID, subject string, before *FeedbackHistoryCursor, limit int) ([]FeedbackHistoryEntry, error) {
	if limit < 1 || limit > 50 {
		return nil, ErrInvalidFeedback
	}
	var beforeTime *time.Time
	var beforeID *string
	if before != nil {
		beforeTime, beforeID = &before.SubmittedAt, &before.AnswerID
	}
	rows, err := store.pool.Query(ctx, `SELECT f.answer_id::text, f.tenant_id, f.subject, f.space_id, f.question,
		f.authorization_snapshot, f.feedback_created_at,
		CASE WHEN repair.status='closed' THEN 'resolved'
			WHEN repair.id IS NOT NULL THEN 'needs_review'
			WHEN f.status='pending' THEN 'queued'
			WHEN f.status='running' THEN 'running'
			WHEN f.status='failed' THEN 'failed'
			WHEN f.result->>'status'='needs_review' THEN 'needs_review'
			ELSE 'completed' END,
		(repair.id IS NOT NULL AND repair.status<>'closed')
		FROM knowledge_repair_feedback f`+linkedFeedbackRepair+`
		WHERE f.tenant_id=$1 AND f.subject=$2 AND `+feedbackTrackingExpiry+`>now() AND f.status IS NOT NULL
		AND ($3::timestamptz IS NULL OR (f.feedback_created_at,f.answer_id)<($3,$4::uuid))
		ORDER BY f.feedback_created_at DESC, f.answer_id DESC LIMIT $5`, tenantID, subject, beforeTime, beforeID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	entries := make([]FeedbackHistoryEntry, 0, limit)
	for rows.Next() {
		var entry FeedbackHistoryEntry
		snapshot := &entry.Snapshot
		if err := rows.Scan(&snapshot.ID, &snapshot.TenantID, &snapshot.Subject, &snapshot.SpaceID, &snapshot.Question,
			&snapshot.Authorization, &entry.SubmittedAt, &entry.Status, &entry.ReviewQueued); err != nil {
			return nil, err
		}
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (store *FeedbackStore) Claim(ctx context.Context, lease time.Duration, maxAttempts int) (Feedback, error) {
	if lease < time.Microsecond || maxAttempts < 1 {
		return Feedback{}, ErrInvalidFeedback
	}
	return scanFeedback(store.pool.QueryRow(ctx, `WITH candidate AS (
		SELECT tenant_id, answer_id, attempts >= $1 AS recovery_only FROM knowledge_repair_feedback
		WHERE expires_at>now()
		AND ((status='pending' AND ready_at<=now()) OR (status='running' AND run_until<=now()))
		ORDER BY feedback_created_at, tenant_id, answer_id FOR UPDATE SKIP LOCKED LIMIT 1
	)
	UPDATE knowledge_repair_feedback f SET status='running', ready_at=NULL,
		attempts=f.attempts+CASE WHEN c.recovery_only THEN 0 ELSE 1 END,
		run_id=$2, run_until=now()+$3::bigint*interval '1 microsecond', updated_at=now()
	FROM candidate c WHERE (f.tenant_id,f.answer_id)=(c.tenant_id,c.answer_id)
	RETURNING `+feedbackColumns+`, c.recovery_only`, maxAttempts, uuid.NewString(), lease.Microseconds()), true)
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
		_, err := completeFeedback(ctx, store.pool, item, status, result, nil)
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
	handoff, err := completeFeedback(ctx, tx, item, status, result, repair.ID)
	if err != nil {
		return err
	}
	if repair.SpaceID != "" && repair.SpaceID != handoff.SpaceID {
		return ErrInvalidFeedback
	}
	origin := FeedbackOrigin{
		AnswerID: item.Snapshot.ID, Subject: item.Snapshot.Subject, Role: handoff.Role,
		Diagnosis: repair.Diagnosis, Evidence: repair.Evidence,
	}
	origin.Original, origin.OriginalReviewable = reviewableFeedbackOriginal(handoff.Answer)
	if repair.FeedbackOrigin != nil {
		origin.Issue = repair.FeedbackOrigin.Issue
	}
	if _, err := tx.Exec(ctx, `INSERT INTO knowledge_repairs
		(tenant_id, id, space_id, question, applicable_scope, expected_answer, status, diagnosis, evidence, error, feedback_origin)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, item.Snapshot.TenantID, repair.ID, handoff.SpaceID, handoff.Question, handoff.ApplicableScope,
		repair.ExpectedAnswer, repair.Status, repair.Diagnosis, repair.Evidence, repair.Error, origin); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

type feedbackHandoff struct {
	SpaceID, Question, ApplicableScope, Role string
	Answer                                   json.RawMessage
}

func reviewableFeedbackOriginal(answer json.RawMessage) (*FeedbackOriginal, bool) {
	var recorded struct {
		RefusalReason string                     `json:"refusal_reason"`
		Citations     []FeedbackCitationIdentity `json:"original_citations"`
	}
	if json.Unmarshal(answer, &recorded) != nil {
		return nil, false
	}
	original := FeedbackOriginal{}
	switch recorded.RefusalReason {
	case query.RefusalNoEvidence, query.RefusalExactEvidenceMissing, query.RefusalEvidenceFiltered,
		query.RefusalInsufficientSupport, query.RefusalContextRequired:
		original.RefusalReason = recorded.RefusalReason
	}
	for _, ref := range recorded.Citations {
		if ref.DocID == "" || ref.ChunkID == "" || releasecenter.ContainsSensitiveData(ref.DocID) ||
			releasecenter.ContainsSensitiveData(ref.ChunkID) || releasecenter.ContainsSensitiveData(ref.DocumentVersionID) ||
			releasecenter.ContainsSensitiveData(ref.GenerationID) {
			continue
		}
		original.Citations = append(original.Citations, ref)
	}
	if original.RefusalReason == "" && len(original.Citations) == 0 {
		return nil, false
	}
	return &original, original.RefusalReason != ""
}

func completeFeedback(ctx context.Context, conn db.Querier, item Feedback, status FeedbackStatus, result json.RawMessage, repairID any) (feedbackHandoff, error) {
	var handoff feedbackHandoff
	err := conn.QueryRow(ctx, lockFeedbackRun+`
		UPDATE knowledge_repair_feedback f
		SET status=$5, result=$6, repair_id=$7, run_id=NULL, run_until=NULL, updated_at=clock_timestamp()
		FROM locked WHERE (f.tenant_id,f.answer_id)=(locked.tenant_id,locked.answer_id)
		AND locked.run_until>clock_timestamp() AND locked.expires_at>clock_timestamp()
		RETURNING f.space_id, f.question, COALESCE(f.authorization_snapshot->>'applicable_scope',''),
			COALESCE(f.authorization_snapshot->>'role',''), CASE WHEN f.repair_id IS NOT NULL THEN f.answer END`,
		item.Snapshot.TenantID, item.Snapshot.Subject, item.Snapshot.ID, item.RunID, status, result, repairID).
		Scan(&handoff.SpaceID, &handoff.Question, &handoff.ApplicableScope, &handoff.Role, &handoff.Answer)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrConflict
	}
	return handoff, err
}

func (store *FeedbackStore) PurgeExpired(ctx context.Context, limit int) (int64, error) {
	if limit < 1 || limit > 1000 {
		return 0, ErrInvalidFeedback
	}
	result, err := store.pool.Exec(ctx, `WITH expired AS (
		SELECT f.tenant_id, f.answer_id FROM knowledge_repair_feedback f`+linkedFeedbackRepair+`
		WHERE `+feedbackTrackingExpiry+`<=now()
		ORDER BY f.expires_at, f.tenant_id, f.answer_id FOR UPDATE OF f SKIP LOCKED LIMIT $1
	), redactable AS (
		SELECT f.tenant_id, f.answer_id FROM knowledge_repair_feedback f`+linkedFeedbackRepair+`
		WHERE f.expires_at<=now() AND `+feedbackTrackingExpiry+`>now()
		AND (f.answer<>'null'::jsonb OR f.citations<>'[]'::jsonb OR f.comment<>'' OR f.result IS NOT NULL)
		ORDER BY f.expires_at, f.tenant_id, f.answer_id FOR UPDATE OF f SKIP LOCKED LIMIT $1
	), redacted AS (
		UPDATE knowledge_repair_feedback f SET answer='null'::jsonb, citations='[]'::jsonb, comment='', result=NULL
		FROM redactable r WHERE (f.tenant_id,f.answer_id)=(r.tenant_id,r.answer_id)
	)
	DELETE FROM knowledge_repair_feedback f USING expired e WHERE (f.tenant_id,f.answer_id)=(e.tenant_id,e.answer_id)`, limit)
	return result.RowsAffected(), err
}
