package knowledgerepair

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"ai-etl-pipeline/internal/db"
	"github.com/jackc/pgx/v5"
)

var (
	ErrNotFound            = errors.New("repair case not found")
	ErrConflict            = errors.New("repair case state changed or release is no longer current")
	ErrOriginalUnavailable = errors.New("original answer cannot be reviewed, select another disposition")
)

type Evidence struct {
	ID   string          `json:"id"`
	Name string          `json:"name"`
	Data json.RawMessage `json:"data"`
}

type ToolCall struct {
	Name       string `json:"name"`
	EvidenceID string `json:"evidence_id"`
}

type Diagnosis struct {
	Disposition    string     `json:"disposition"`
	Summary        string     `json:"summary"`
	Recommendation string     `json:"recommendation"`
	EvidenceIDs    []string   `json:"evidence_ids"`
	ToolCalls      []ToolCall `json:"tool_calls"`
}

type Citation struct {
	DocID             string `json:"doc_id"`
	ChunkID           string `json:"chunk_id"`
	FileName          string `json:"file_name"`
	Content           string `json:"content"`
	DocumentVersionID string `json:"document_version_id"`
	GenerationID      string `json:"generation_id"`
}

type Probe struct {
	Answer        string     `json:"answer"`
	RefusalReason string     `json:"refusal_reason,omitempty"`
	Citations     []Citation `json:"citations"`
}

type Verification struct {
	ID                string `json:"id,omitempty"`
	ReleaseRequestID  string `json:"release_request_id,omitempty"`
	Username          string `json:"username,omitempty"`
	Subject           string `json:"subject,omitempty"`
	Role              string `json:"role,omitempty"`
	DocumentID        string `json:"document_id,omitempty"`
	DocumentVersionID string `json:"document_version_id,omitempty"`
	GenerationID      string `json:"generation_id,omitempty"`
	Probe
	VerifiedAt time.Time `json:"verified_at"`
}

func (v *Verification) ConfirmationID() string {
	if v == nil {
		return ""
	}
	if v.ID != "" {
		return v.ID
	}
	return v.VerifiedAt.Format(time.RFC3339Nano)
}

type FeedbackCitationIdentity struct {
	DocID             string `json:"doc_id"`
	ChunkID           string `json:"chunk_id"`
	DocumentVersionID string `json:"document_version_id,omitempty"`
	GenerationID      string `json:"generation_id,omitempty"`
}

type FeedbackOriginal struct {
	RefusalReason string                     `json:"refusal_reason,omitempty"`
	Citations     []FeedbackCitationIdentity `json:"citations,omitempty"`
}

type FeedbackOrigin struct {
	AnswerID           string            `json:"answer_id,omitempty"`
	Subject            string            `json:"subject,omitempty"`
	Role               string            `json:"role,omitempty"`
	Issue              string            `json:"issue,omitempty"`
	Original           *FeedbackOriginal `json:"original,omitempty"`
	OriginalReviewable bool              `json:"original_reviewable"`
	Diagnosis          *Diagnosis        `json:"diagnosis,omitempty"`
	Evidence           []Evidence        `json:"evidence,omitempty"`
}

const (
	ActionNoChange       = "no_change"
	ActionNotDetermined  = "not_determined"
	ActionAwaitingSource = "awaiting_source"
	ActionRetrieval      = "retrieval"
	ActionPublication    = "publication"
	OutcomeCorrected     = "corrected"
)

type Triage struct {
	ID               string `json:"id"`
	Action           string `json:"action"`
	Note             string `json:"note"`
	ReleaseRequestID string `json:"release_request_id,omitempty"`
}

type Resolution struct {
	Outcome string `json:"outcome"`
	Reason  string `json:"reason"`
}

type Case struct {
	ID              string          `json:"id"`
	SpaceID         string          `json:"space_id"`
	Question        string          `json:"question"`
	ApplicableScope string          `json:"applicable_scope,omitempty"`
	ExpectedAnswer  string          `json:"expected_answer,omitempty"`
	Status          string          `json:"status"`
	Diagnosis       *Diagnosis      `json:"diagnosis,omitempty"`
	Evidence        []Evidence      `json:"evidence,omitempty"`
	Verification    *Verification   `json:"verification,omitempty"`
	FeedbackOrigin  *FeedbackOrigin `json:"feedback_origin,omitempty"`
	Triage          *Triage         `json:"triage,omitempty"`
	Resolution      *Resolution     `json:"resolution,omitempty"`
	Error           string          `json:"error,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
	UpdatedAt       time.Time       `json:"updated_at"`
}

type Store struct {
	pool db.Querier
}

func NewStore(pool db.Querier) *Store {
	return &Store{pool: pool}
}

const effectiveStatus = `CASE WHEN run_until <= now() THEN
		CASE status WHEN 'diagnosing' THEN 'diagnosis_failed' ELSE 'verification_failed' END
	ELSE status END`

const caseColumns = `id::text, space_id, question, applicable_scope, expected_answer, ` + effectiveStatus + `,
	diagnosis, evidence, verification, feedback_origin, triage, resolution,
	CASE WHEN run_until <= now() THEN 'operation interrupted, retry the case' ELSE error END,
	created_at, updated_at`

func scanCase(row pgx.Row) (Case, error) {
	var item Case
	err := row.Scan(&item.ID, &item.SpaceID, &item.Question, &item.ApplicableScope, &item.ExpectedAnswer,
		&item.Status, &item.Diagnosis, &item.Evidence, &item.Verification,
		&item.FeedbackOrigin, &item.Triage, &item.Resolution,
		&item.Error, &item.CreatedAt, &item.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		err = ErrNotFound
	}
	return item, err
}

func (s *Store) Create(ctx context.Context, tenantID string, item Case) (Case, error) {
	return scanCase(s.pool.QueryRow(ctx, `INSERT INTO knowledge_repairs
		(tenant_id, id, space_id, question, applicable_scope, expected_answer, status)
		VALUES ($1,$2,$3,$4,$5,$6,'open') RETURNING `+caseColumns,
		tenantID, item.ID, item.SpaceID, item.Question, item.ApplicableScope, item.ExpectedAnswer))
}

func (s *Store) Get(ctx context.Context, tenantID, id string) (Case, error) {
	return scanCase(s.pool.QueryRow(ctx, `SELECT `+caseColumns+`
		FROM knowledge_repairs WHERE tenant_id=$1 AND id=$2`, tenantID, id))
}

func (s *Store) List(ctx context.Context, tenantID, spaceID, status string, offset int) ([]Case, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, space_id, question, applicable_scope, expected_answer, `+
		effectiveStatus+`, created_at, updated_at, triage, resolution
		FROM knowledge_repairs WHERE tenant_id=$1 AND ($2='' OR space_id=$2)
		AND ($4='all' OR ($4='active' AND status<>'closed') OR `+effectiveStatus+`=$4)
		ORDER BY updated_at DESC,id LIMIT 25 OFFSET $3`, tenantID, spaceID, offset, status)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Case, 0)
	for rows.Next() {
		var item Case
		err := rows.Scan(&item.ID, &item.SpaceID, &item.Question, &item.ApplicableScope, &item.ExpectedAnswer,
			&item.Status, &item.CreatedAt, &item.UpdatedAt, &item.Triage, &item.Resolution)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) Begin(ctx context.Context, tenantID, id, runID, status, expectedAnswer, triageID string) (Case, error) {
	item, err := scanCase(s.pool.QueryRow(ctx, `UPDATE knowledge_repairs SET status=$4,
		error='', expected_answer=COALESCE(NULLIF($5,''),expected_answer),
		run_id=$3, run_until=clock_timestamp()+interval '65 seconds', updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND id=$2 AND (run_until IS NULL OR run_until<=clock_timestamp())
		AND (($4='diagnosing' AND status NOT IN ('verified','closed'))
			OR ($4='verifying' AND triage->>'id'=$6 AND triage->>'action' IN ('publication','retrieval') AND status<>'closed'))
		RETURNING `+caseColumns, tenantID, id, runID, status, expectedAnswer, triageID))
	if errors.Is(err, ErrNotFound) {
		err = ErrConflict
	}
	return item, err
}

func (s *Store) Finish(ctx context.Context, tenantID, id, runID string, result Case) (Case, error) {
	item, err := scanCase(s.pool.QueryRow(ctx, `WITH locked AS MATERIALIZED (
		SELECT run_until FROM knowledge_repairs WHERE tenant_id=$1 AND id=$2 AND run_id=$3 FOR UPDATE
	)
	UPDATE knowledge_repairs SET status=$4,
		error=$5, diagnosis=$6, evidence=$7, verification=$8,
		run_id=NULL, run_until=NULL, updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND id=$2 AND run_id=$3 AND EXISTS (SELECT 1 FROM locked WHERE run_until>clock_timestamp())
		RETURNING `+caseColumns,
		tenantID, id, runID, result.Status, result.Error, result.Diagnosis, result.Evidence, result.Verification))
	if errors.Is(err, ErrNotFound) {
		err = ErrConflict
	}
	return item, err
}
