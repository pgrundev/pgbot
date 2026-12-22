-- Registered copies of workbook files, so other local clients can read them
-- without being given file paths.
CREATE TABLE IF NOT EXISTS workbooks (
    workbook_id TEXT PRIMARY KEY,
    title       TEXT    NOT NULL,
    updated_at  INTEGER NOT NULL,
    doc         TEXT    NOT NULL
);
