ALTER TABLE knowledge_repairs
    ADD COLUMN feedback_origin JSONB,
    ADD COLUMN triage JSONB,
    ADD COLUMN resolution JSONB;

UPDATE knowledge_repairs AS repair
SET feedback_origin = jsonb_strip_nulls(jsonb_build_object(
    'answer_id', feedback.answer_id,
    'subject', feedback.subject,
    'role', feedback.authorization_snapshot->>'role',
    'diagnosis', repair.diagnosis,
    'evidence', repair.evidence
))
FROM knowledge_repair_feedback AS feedback
WHERE (repair.tenant_id, repair.id) = (feedback.tenant_id, feedback.repair_id);

UPDATE knowledge_repairs
SET feedback_origin = jsonb_strip_nulls(jsonb_build_object('diagnosis', diagnosis, 'evidence', evidence))
WHERE feedback_origin IS NULL AND evidence @> '[{"name":"feedback"}]'::jsonb;

CREATE INDEX knowledge_repairs_active_idx
    ON knowledge_repairs (tenant_id, updated_at DESC, id) WHERE status <> 'closed';

CREATE INDEX knowledge_repair_feedback_owner_idx
    ON knowledge_repair_feedback (tenant_id, subject, feedback_created_at DESC, answer_id DESC)
    WHERE status IS NOT NULL;

UPDATE knowledge_repair_feedback SET expires_at = created_at + INTERVAL '720 hours'
WHERE status IS NOT NULL AND expires_at > now();
