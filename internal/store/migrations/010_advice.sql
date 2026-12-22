-- One row per recommendation per target, keyed by the stable advice id. doc is
-- the latest full document; digest covers only what a reader acts on, so moving
-- numbers do not count as a change.
CREATE TABLE IF NOT EXISTS advice (
    fingerprint  TEXT    NOT NULL,
    advice_id    TEXT    NOT NULL,
    advisor      TEXT    NOT NULL,
    state        TEXT    NOT NULL,
    severity     TEXT    NOT NULL,
    digest       TEXT    NOT NULL,
    doc          TEXT    NOT NULL,
    first_seen   INTEGER NOT NULL,
    last_seen    INTEGER NOT NULL,
    changed_at   INTEGER NOT NULL,
    reason       TEXT    NOT NULL DEFAULT '',
    PRIMARY KEY (fingerprint, advice_id)
);
