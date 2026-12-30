CREATE TABLE knowledge_repair_feedback (
    tenant_id TEXT NOT NULL,
    answer_id UUID NOT NULL,
    subject TEXT NOT NULL CHECK (subject <> ''),
    space_id TEXT NOT NULL,
    question TEXT NOT NULL,
    answer JSONB NOT NULL,
    citations JSONB NOT NULL,
    authorization_snapshot JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL,
    expires_at TIMESTAMPTZ NOT NULL,
    feedback_created_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ,
    comment TEXT NOT NULL DEFAULT '',
    status TEXT CHECK (status IN ('pending', 'running', 'completed', 'failed')),
    result JSONB,
    repair_id UUID,
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    ready_at TIMESTAMPTZ,
    run_id UUID,
    run_until TIMESTAMPTZ,
    PRIMARY KEY (tenant_id, answer_id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES knowledge_spaces (tenant_id, id) ON DELETE CASCADE,
    FOREIGN KEY (tenant_id, repair_id) REFERENCES knowledge_repairs (tenant_id, id) DEFERRABLE INITIALLY DEFERRED,
    CHECK (expires_at > created_at AND expires_at <= created_at + INTERVAL '720 hours'),
    CHECK ((status IS NULL) = (feedback_created_at IS NULL)),
    CHECK ((status IS NULL) = (updated_at IS NULL)),
    CHECK ((status IS NOT DISTINCT FROM 'pending') = (ready_at IS NOT NULL)),
    CHECK ((run_id IS NULL) = (run_until IS NULL)),
    CHECK ((status IS NOT DISTINCT FROM 'running') = (run_id IS NOT NULL)),
    CHECK (repair_id IS NULL OR status IN ('completed', 'failed'))
);

CREATE INDEX knowledge_repair_feedback_queue_idx
    ON knowledge_repair_feedback (feedback_created_at, tenant_id, answer_id)
    WHERE status IN ('pending', 'running');

CREATE INDEX knowledge_repair_feedback_expiry_idx
    ON knowledge_repair_feedback (expires_at, tenant_id, answer_id);
