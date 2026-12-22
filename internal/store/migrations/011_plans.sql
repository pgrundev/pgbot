-- Sanitized plans only (internal/plan documents); the original text is never kept.
CREATE TABLE IF NOT EXISTS plans (
    plan_id        TEXT PRIMARY KEY,
    fingerprint    TEXT    NOT NULL DEFAULT '', -- '' = not tied to a target
    observed_at    INTEGER NOT NULL,
    imported_at    INTEGER NOT NULL,
    source         TEXT    NOT NULL,
    mode           TEXT    NOT NULL,
    query_id       TEXT    NOT NULL DEFAULT '',
    structure_hash TEXT    NOT NULL,
    doc            TEXT    NOT NULL
);
CREATE INDEX IF NOT EXISTS plans_by_query ON plans (query_id, observed_at);
