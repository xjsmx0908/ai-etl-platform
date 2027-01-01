CREATE TABLE knowledge_repairs (
    tenant_id TEXT NOT NULL,
    id UUID NOT NULL,
    space_id TEXT NOT NULL CHECK (space_id <> 'user-uploads'),
    question TEXT NOT NULL,
    expected_answer TEXT NOT NULL DEFAULT '',
    status TEXT NOT NULL CHECK (status IN (
        'open', 'diagnosing', 'diagnosed', 'diagnosis_failed',
        'verifying', 'verified', 'verification_failed', 'closed'
    )),
    diagnosis JSONB,
    evidence JSONB,
    verification JSONB,
    error TEXT NOT NULL DEFAULT '',
    run_id UUID,
    run_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    PRIMARY KEY (tenant_id, id),
    FOREIGN KEY (tenant_id, space_id) REFERENCES knowledge_spaces(tenant_id, id) ON DELETE CASCADE,
    CHECK ((run_id IS NULL) = (run_until IS NULL))
);

CREATE INDEX knowledge_repairs_recent_idx
    ON knowledge_repairs (tenant_id, updated_at DESC, id);
