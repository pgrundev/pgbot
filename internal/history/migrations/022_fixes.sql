-- What was done about a problem, and what came of it. A fix is a record of its own:
-- the states of incidents do not depend on it. Fixes are written by people and by CI,
-- so they are few, and retention does not remove them.
CREATE TABLE IF NOT EXISTS fixes (
    target     TEXT NOT NULL,
    id         TEXT NOT NULL,
    created_at INTEGER NOT NULL,
    doc        TEXT NOT NULL,              -- history.Fix JSON, without its checks
    PRIMARY KEY (target, id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS fix_checks (
    target TEXT NOT NULL, fix_id TEXT NOT NULL, name TEXT NOT NULL, -- 1h, 24h, 7d
    at INTEGER NOT NULL,
    report TEXT NOT NULL,                  -- outcome.Report JSON
    PRIMARY KEY (target, fix_id, name)
) WITHOUT ROWID;

-- What inspections said about the indexes of fixes: use and size.
CREATE TABLE IF NOT EXISTS fix_indexes (
    target TEXT NOT NULL, fix_id TEXT NOT NULL, at INTEGER NOT NULL,
    scans INTEGER NOT NULL, bytes INTEGER NOT NULL,
    PRIMARY KEY (target, fix_id, at)
) WITHOUT ROWID;
