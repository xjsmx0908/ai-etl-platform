UPDATE knowledge_repairs
SET feedback_origin = CASE
    WHEN COALESCE(feedback_origin->'original'->>'refusal_reason', '') <> ''
        THEN feedback_origin #- '{original,citations}'
    ELSE feedback_origin - 'original'
END
WHERE feedback_origin->'original' ? 'citations';
