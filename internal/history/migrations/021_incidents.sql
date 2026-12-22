-- What `pgbot monitor run` found out about problems over time. incidents is a
-- log, one row per episode; incident_state and incident_baselines are what the
-- next evaluation needs of the ones before (JSON of internal/incident).
CREATE TABLE IF NOT EXISTS incidents (
    target      TEXT NOT NULL,
    kind        TEXT NOT NULL,
    key         TEXT NOT NULL,             -- a root blocker or a query; '' for the database
    opened_at   INTEGER NOT NULL,
    seen_at     INTEGER NOT NULL,          -- end of the last batch that said something about it
    resolved_at INTEGER,                   -- NULL: not known to have ended
    doc         TEXT NOT NULL,             -- history.Incident JSON
    evidence    TEXT,                      -- of the worst moment
    PRIMARY KEY (target, kind, key, opened_at)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS incidents_time ON incidents(target, opened_at);

CREATE TABLE IF NOT EXISTS incident_state (target TEXT PRIMARY KEY, doc TEXT NOT NULL) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS incident_baselines (
    target TEXT NOT NULL, key TEXT NOT NULL, doc TEXT NOT NULL,
    PRIMARY KEY (target, key)
) WITHOUT ROWID;
