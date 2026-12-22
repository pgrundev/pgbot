-- RAW text (utility statements keep their literals): scrub before use. "own"
-- marks PGBot's statements, which carry its marker. "control" is session and
-- transaction control: PGBot's only where role, the one it logs in with, ran it.
SELECT DISTINCT ON (s.queryid) s.queryid,
       left(s.query, 8000) AS query,
       position('/* pgbot:' IN s.query) > 0 AS own,
       s.query ~* '^\s*(set|show|reset|begin|start|commit|rollback|discard|deallocate)\M' AS control,
       (SELECT oid FROM pg_roles WHERE rolname = current_user) AS role
FROM %[1]s(true) s
WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND s.queryid = ANY ($1::bigint[])
ORDER BY s.queryid, own DESC
