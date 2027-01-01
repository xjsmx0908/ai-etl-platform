package knowledgerepair

import (
	"context"
	"errors"
	"time"

	"ai-etl-pipeline/internal/query"
	"github.com/jackc/pgx/v5"
)

func (s *Store) SaveTriage(ctx context.Context, tenantID, id string, revision time.Time, triage Triage) (Case, bool, error) {
	item, err := scanCase(s.pool.QueryRow(ctx, `UPDATE knowledge_repairs SET triage=$4, verification=NULL,
		status=CASE WHEN diagnosis IS NOT NULL THEN 'diagnosed'
			WHEN status IN ('diagnosing','diagnosis_failed') THEN 'diagnosis_failed' ELSE 'open' END,
		run_id=NULL, run_until=NULL, error='', updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND id=$2 AND updated_at=$3 AND status<>'closed'
		AND (run_until IS NULL OR run_until<=clock_timestamp())
		AND ($5 <> 'no_change' OR feedback_origin IS NULL OR feedback_origin @> '{"original_reviewable":true}')
		AND (triage - 'id') IS DISTINCT FROM ($4::jsonb - 'id') RETURNING `+caseColumns,
		tenantID, id, revision, triage, triage.Action))
	if !errors.Is(err, ErrNotFound) {
		return item, err == nil, err
	}
	item, err = s.Get(ctx, tenantID, id)
	if err != nil {
		return item, false, err
	}
	if triage.Action == ActionNoChange && item.FeedbackOrigin != nil && !item.FeedbackOrigin.OriginalReviewable {
		return Case{}, false, ErrOriginalUnavailable
	}
	if item.Triage != nil && item.Status != "closed" && item.Triage.Action == triage.Action &&
		item.Triage.Note == triage.Note && item.Triage.ReleaseRequestID == triage.ReleaseRequestID {
		return item, false, nil
	}
	return Case{}, false, ErrConflict
}

func (s *Store) Close(ctx context.Context, tenantID, id, triageID, verificationID, reason string) (Case, bool, error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return Case{}, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	item, err := scanCase(tx.QueryRow(ctx, `SELECT `+caseColumns+`
		FROM knowledge_repairs WHERE tenant_id=$1 AND id=$2 FOR UPDATE`, tenantID, id))
	if err != nil {
		return Case{}, false, err
	}
	if item.Triage == nil || item.Triage.ID != triageID || item.Status == "diagnosing" || item.Status == "verifying" {
		return Case{}, false, ErrConflict
	}
	outcome := item.Triage.Action
	switch item.Triage.Action {
	case ActionNoChange, ActionNotDetermined:
		if verificationID != "" {
			return Case{}, false, ErrConflict
		}
	case ActionPublication, ActionRetrieval:
		outcome = OutcomeCorrected
		if verificationID == "" || verificationID != item.Verification.ConfirmationID() {
			return Case{}, false, ErrConflict
		}
	default:
		return Case{}, false, ErrConflict
	}
	resolution := Resolution{Outcome: outcome, Reason: reason}
	if item.Status == "closed" {
		if item.Resolution != nil && *item.Resolution == resolution {
			return item, false, nil
		}
		return Case{}, false, ErrConflict
	}
	if outcome == ActionNoChange && item.FeedbackOrigin != nil && !item.FeedbackOrigin.OriginalReviewable {
		return Case{}, false, ErrOriginalUnavailable
	}
	if outcome == OutcomeCorrected {
		if item.Status != "verified" {
			return Case{}, false, ErrConflict
		}
		if err := requireCurrentVerification(ctx, tx, tenantID, item); err != nil {
			return Case{}, false, err
		}
	}
	item, err = scanCase(tx.QueryRow(ctx, `UPDATE knowledge_repairs SET resolution=$3,
		status='closed', error='', run_id=NULL, run_until=NULL, updated_at=clock_timestamp()
		WHERE tenant_id=$1 AND id=$2 RETURNING `+caseColumns, tenantID, id, resolution))
	if err != nil {
		return Case{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return Case{}, false, err
	}
	return item, true, nil
}

func requireCurrentVerification(ctx context.Context, tx pgx.Tx, tenantID string, item Case) error {
	verification := item.Verification
	if verification.Subject == "" || (verification.Role != "readonly" && verification.Role != "user" && verification.Role != "admin") {
		return ErrConflict
	}
	if origin := item.FeedbackOrigin; (origin != nil && (origin.Subject != verification.Subject || origin.Role != verification.Role)) ||
		(origin == nil && verification.Role == "admin") {
		return ErrConflict
	}
	if err := requireLockedRow(tx.QueryRow(ctx, `SELECT 1 FROM users u JOIN knowledge_spaces space ON space.tenant_id=u.tenant_id
		WHERE u.tenant_id=$1 AND space.id=$2 AND u.id::text=$3 AND u.role=$4 AND u.active AND space.active
		FOR SHARE OF u, space`, tenantID, item.SpaceID, verification.Subject, verification.Role)); err != nil {
		return err
	}
	if verification.Role != "admin" {
		if err := requireLockedRow(tx.QueryRow(ctx, `SELECT 1 FROM knowledge_space_members
			WHERE tenant_id=$1 AND space_id=$2 AND user_id::text=$3 FOR SHARE`,
			tenantID, item.SpaceID, verification.Subject)); err != nil {
			return err
		}
	}
	if item.Triage.Action == ActionPublication {
		if verification.ReleaseRequestID == "" || verification.ReleaseRequestID != item.Triage.ReleaseRequestID {
			return ErrConflict
		}
		if err := requireLockedRow(tx.QueryRow(ctx, `SELECT 1 FROM release_center_requests
			WHERE tenant_id=$1 AND request_id=$2 AND state='published' AND document_id=$3
			AND document_version_id=$4 AND generation_id=$5 FOR SHARE`, tenantID, verification.ReleaseRequestID,
			verification.DocumentID, verification.DocumentVersionID, verification.GenerationID)); err != nil {
			return err
		}
	}
	if len(verification.Citations) == 0 {
		return ErrConflict
	}
	permissions := query.AllowedPermissionsForRole(verification.Role)
	for _, citation := range verification.Citations {
		if err := requireLockedRow(tx.QueryRow(ctx, `SELECT 1 FROM document_releases rel JOIN documents doc
			ON doc.tenant_id=rel.tenant_id AND doc.doc_id=rel.document_id
			WHERE rel.tenant_id=$1 AND doc.knowledge_space_id=$2 AND rel.document_id=$3
			AND rel.published_version_id=$4 AND rel.published_generation_id=$5
			AND doc.publication_status='published' AND doc.doc_status='active' AND doc.deletion_status='active'
			AND doc.permission=ANY($6) FOR SHARE OF doc, rel`, tenantID, item.SpaceID, citation.DocID,
			citation.DocumentVersionID, citation.GenerationID, permissions)); err != nil {
			return err
		}
	}
	return nil
}

func requireLockedRow(row pgx.Row) error {
	var found int
	err := row.Scan(&found)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrConflict
	}
	return err
}
