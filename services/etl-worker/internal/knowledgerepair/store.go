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
	ErrNotFound = errors.New("repair case not found")
	ErrConflict = errors.New("repair case state changed or release is no longer current")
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
	ReleaseRequestID  string `json:"release_request_id"`
	Username          string `json:"username"`
	DocumentID        string `json:"document_id"`
	DocumentVersionID string `json:"document_version_id"`
	GenerationID      string `json:"generation_id"`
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

type Case struct {
	ID              string        `json:"id"`
	SpaceID         string        `json:"space_id"`
	Question        string        `json:"question"`
	ApplicableScope string        `json:"applicable_scope,omitempty"`
	ExpectedAnswer  string        `json:"expected_answer,omitempty"`
	Status          string        `json:"status"`
	Diagnosis       *Diagnosis    `json:"diagnosis,omitempty"`
	Evidence        []Evidence    `json:"evidence,omitempty"`
	Verification    *Verification `json:"verification,omitempty"`
	Error           string        `json:"error,omitempty"`
	CreatedAt       time.Time     `json:"created_at"`
	UpdatedAt       time.Time     `json:"updated_at"`
}

type Store struct {
	pool db.Querier
}

func NewStore(pool db.Querier) *Store {
	return &Store{pool: pool}
}

const caseColumns = `id::text, space_id, question, applicable_scope, expected_answer,
	CASE WHEN run_until <= now() THEN
		CASE status WHEN 'diagnosing' THEN 'diagnosis_failed' ELSE 'verification_failed' END
	ELSE status END,
	diagnosis, evidence, verification,
	CASE WHEN run_until <= now() THEN 'operation interrupted, retry the case' ELSE error END,
	created_at, updated_at`

func scanCase(row pgx.Row) (Case, error) {
	var item Case
	err := row.Scan(&item.ID, &item.SpaceID, &item.Question, &item.ApplicableScope, &item.ExpectedAnswer,
		&item.Status, &item.Diagnosis, &item.Evidence, &item.Verification,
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

func (s *Store) List(ctx context.Context, tenantID, spaceID string, offset int) ([]Case, error) {
	rows, err := s.pool.Query(ctx, `SELECT id::text, space_id, question, applicable_scope, expected_answer,
		CASE WHEN run_until <= now() THEN
			CASE status WHEN 'diagnosing' THEN 'diagnosis_failed' ELSE 'verification_failed' END
		ELSE status END, created_at, updated_at
		FROM knowledge_repairs WHERE tenant_id=$1 AND ($2='' OR space_id=$2)
		ORDER BY updated_at DESC,id LIMIT 25 OFFSET $3`, tenantID, spaceID, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	items := make([]Case, 0)
	for rows.Next() {
		var item Case
		err := rows.Scan(&item.ID, &item.SpaceID, &item.Question, &item.ApplicableScope, &item.ExpectedAnswer,
			&item.Status, &item.CreatedAt, &item.UpdatedAt)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (s *Store) Begin(ctx context.Context, tenantID, id, runID, status, expectedAnswer string) (Case, error) {
	item, err := scanCase(s.pool.QueryRow(ctx, `UPDATE knowledge_repairs SET status=$4,
		error='', expected_answer=COALESCE(NULLIF($5,''),expected_answer),
		run_id=$3, run_until=now()+interval '65 seconds', updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND (run_until IS NULL OR run_until<=now())
		AND (($4='diagnosing' AND status NOT IN ('verified','closed'))
			OR ($4='verifying' AND diagnosis IS NOT NULL AND status<>'closed'))
		RETURNING `+caseColumns, tenantID, id, runID, status, expectedAnswer))
	if errors.Is(err, ErrNotFound) {
		err = ErrConflict
	}
	return item, err
}

func (s *Store) Finish(ctx context.Context, tenantID, id, runID string, result Case) (Case, error) {
	item, err := scanCase(s.pool.QueryRow(ctx, `UPDATE knowledge_repairs SET status=$4,
		error=$5, diagnosis=$6, evidence=$7, verification=$8,
		run_id=NULL, run_until=NULL, updated_at=now()
		WHERE tenant_id=$1 AND id=$2 AND run_id=$3 AND run_until>now()
		RETURNING `+caseColumns,
		tenantID, id, runID, result.Status, result.Error, result.Diagnosis, result.Evidence, result.Verification))
	if errors.Is(err, ErrNotFound) {
		err = ErrConflict
	}
	return item, err
}

func (s *Store) Close(ctx context.Context, tenantID, id, verificationID string) (Case, bool, error) {
	item, err := scanCase(s.pool.QueryRow(ctx, `UPDATE knowledge_repairs AS repair
		SET status='closed', updated_at=now()
		WHERE repair.tenant_id=$1 AND repair.id=$2 AND repair.status='verified'
		AND COALESCE(NULLIF(repair.verification->>'id',''), repair.verification->>'verified_at')=$3
		AND EXISTS (SELECT 1 FROM document_releases rel
			JOIN documents doc ON doc.tenant_id=rel.tenant_id AND doc.doc_id=rel.document_id
			WHERE rel.tenant_id=repair.tenant_id AND rel.document_id=repair.verification->>'document_id'
			  AND doc.knowledge_space_id=repair.space_id AND doc.publication_status='published'
			  AND doc.doc_status='active' AND doc.deletion_status='active'
			  AND rel.published_version_id=repair.verification->>'document_version_id'
			  AND rel.published_generation_id=repair.verification->>'generation_id'
			FOR SHARE OF rel, doc)
		RETURNING `+caseColumns, tenantID, id, verificationID))
	if !errors.Is(err, ErrNotFound) {
		return item, err == nil, err
	}
	item, err = s.Get(ctx, tenantID, id)
	if err != nil {
		return item, false, err
	}
	if item.Status != "closed" || item.Verification.ConfirmationID() != verificationID {
		return Case{}, false, ErrConflict
	}
	return item, false, nil
}
