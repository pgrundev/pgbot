-- What the continuous collector (`pgbot monitor run`) keeps. This is a separate
-- file from baselines.db: that store evicts inspect baselines when its file
-- passes a size cap, so growing it with samples would delete someone's history.
--
-- Times are UTC. ts is unix seconds at the start of a bucket; at is unix
-- milliseconds. res is the bucket length in seconds: 60, folded to 3600 later.
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS targets (
    target     TEXT PRIMARY KEY,           -- engine fingerprint
    identity   TEXT    NOT NULL,           -- telemetry.Target JSON
    first_at   INTEGER NOT NULL,           -- collection started
    last_at    INTEGER NOT NULL            -- end of the newest batch
) WITHOUT ROWID;

-- Which target a connection led to last time (key is a hash), so an unreachable
-- source can still be named after a restart.
CREATE TABLE IF NOT EXISTS connections (key TEXT PRIMARY KEY, target TEXT NOT NULL) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS batches (
    batch_id   TEXT PRIMARY KEY,
    target     TEXT    NOT NULL,
    epoch      TEXT    NOT NULL,
    seq        INTEGER NOT NULL,
    start_at   INTEGER NOT NULL,
    end_at     INTEGER NOT NULL,
    mode       TEXT    NOT NULL,
    collectors TEXT    NOT NULL
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS batches_time ON batches(target, end_at);

CREATE TABLE IF NOT EXISTS coverage (
    target TEXT NOT NULL, res INTEGER NOT NULL, ts INTEGER NOT NULL,
    wall REAL NOT NULL, covered REAL NOT NULL,
    polls INTEGER NOT NULL, failed INTEGER NOT NULL, missed INTEGER NOT NULL, dropped INTEGER NOT NULL,
    reason TEXT NOT NULL DEFAULT '',       -- why activity was not observed, if it was not
    PRIMARY KEY (target, ts, res)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS load (
    target TEXT NOT NULL, res INTEGER NOT NULL, ts INTEGER NOT NULL,
    wait_class TEXT NOT NULL, wait_event TEXT NOT NULL, query_id TEXT NOT NULL,
    seconds REAL NOT NULL, samples INTEGER NOT NULL,
    PRIMARY KEY (target, ts, res, wait_class, wait_event, query_id)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS queries (
    target TEXT NOT NULL, res INTEGER NOT NULL, ts INTEGER NOT NULL,
    query_id TEXT NOT NULL, user_scope TEXT NOT NULL, top_level INTEGER NOT NULL,
    calls INTEGER NOT NULL, total_ms REAL NOT NULL, rows INTEGER NOT NULL,
    hit INTEGER NOT NULL, read INTEGER NOT NULL, temp INTEGER NOT NULL, wal INTEGER NOT NULL,
    partial INTEGER NOT NULL,
    PRIMARY KEY (target, ts, res, query_id, user_scope, top_level)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS query_text (
    target TEXT NOT NULL, query_id TEXT NOT NULL, text TEXT NOT NULL, last_ts INTEGER NOT NULL,
    PRIMARY KEY (target, query_id)
) WITHOUT ROWID;

-- A gauge's mean is sum/n; a delta's rate is sum/interval_s.
CREATE TABLE IF NOT EXISTS metrics (
    target TEXT NOT NULL, res INTEGER NOT NULL, ts INTEGER NOT NULL,
    name TEXT NOT NULL, dim TEXT NOT NULL,
    sum REAL NOT NULL, max REAL NOT NULL, n INTEGER NOT NULL, interval_s REAL NOT NULL,
    PRIMARY KEY (target, name, dim, ts, res)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS sessions (
    target TEXT NOT NULL, at INTEGER NOT NULL, pid INTEGER NOT NULL, backend_start INTEGER NOT NULL, -- microseconds
    sample TEXT NOT NULL,                  -- telemetry.SessionSample JSON
    PRIMARY KEY (target, at, pid, backend_start)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS edges (
    target TEXT NOT NULL, at INTEGER NOT NULL,
    waiter_pid INTEGER NOT NULL, waiter_start INTEGER NOT NULL,
    blocker_pid INTEGER NOT NULL, blocker_start INTEGER NOT NULL,
    edge TEXT NOT NULL,                    -- telemetry.BlockEdge JSON
    PRIMARY KEY (target, at, waiter_pid, waiter_start, blocker_pid, blocker_start)
) WITHOUT ROWID;

CREATE TABLE IF NOT EXISTS logs (
    target TEXT NOT NULL, event_id TEXT NOT NULL, at INTEGER NOT NULL,
    category TEXT NOT NULL, severity TEXT NOT NULL, scope TEXT NOT NULL, query_id TEXT NOT NULL,
    n INTEGER NOT NULL, event TEXT NOT NULL, -- telemetry.LogEvent JSON
    PRIMARY KEY (target, event_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS logs_time ON logs(target, at);

CREATE TABLE IF NOT EXISTS plans (
    target TEXT NOT NULL, plan_id TEXT NOT NULL, at INTEGER NOT NULL,
    query_id TEXT NOT NULL, structure_hash TEXT NOT NULL,
    record TEXT NOT NULL,                  -- telemetry.PlanRecord JSON
    PRIMARY KEY (target, plan_id)
) WITHOUT ROWID;
CREATE INDEX IF NOT EXISTS plans_time ON plans(target, at);

CREATE TABLE IF NOT EXISTS hosts (
    target TEXT NOT NULL, at INTEGER NOT NULL, sample TEXT NOT NULL, PRIMARY KEY (target, at)
) WITHOUT ROWID;

-- Where log reading resumes. Written with the batch that carried the events, so
-- a crash neither loses nor repeats them.
CREATE TABLE IF NOT EXISTS log_cursors (target TEXT PRIMARY KEY, cursor TEXT NOT NULL) WITHOUT ROWID;
