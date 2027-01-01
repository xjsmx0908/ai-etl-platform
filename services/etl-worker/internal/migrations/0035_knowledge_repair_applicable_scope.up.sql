ALTER TABLE knowledge_repairs ADD COLUMN applicable_scope TEXT NOT NULL DEFAULT '';

UPDATE knowledge_repairs repair
SET applicable_scope = feedback.authorization_snapshot->>'applicable_scope'
FROM knowledge_repair_feedback feedback
WHERE repair.tenant_id = feedback.tenant_id AND repair.id = feedback.repair_id
  AND COALESCE(feedback.authorization_snapshot->>'applicable_scope', '') <> '';

UPDATE knowledge_repairs
SET status = 'verification_failed', verification = NULL, run_id = NULL, run_until = NULL,
    error = 'Verification must be rerun with the original applicable scope.', updated_at = now()
WHERE applicable_scope <> '' AND status IN ('verifying', 'verified');
