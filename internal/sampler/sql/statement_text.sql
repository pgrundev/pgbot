-- RAW text (utility statements keep their literals): scrub before use. "own"
-- marks PGBot's statements: the marker, or session and transaction control
-- issued by the role this collector logs in with.
SELECT DISTINCT ON (s.queryid) s.queryid,
       left(s.query, 8000) AS query,
       (position('/* pgbot:' IN s.query) > 0
        OR (s.userid = (SELECT oid FROM pg_roles WHERE rolname = current_user)
            AND s.query ~* '^\s*(set|show|reset|begin|start|commit|rollback|discard|deallocate)\M')) AS own
FROM %[1]s(true) s
WHERE s.dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
  AND s.queryid = ANY ($1::bigint[])
ORDER BY s.queryid, own DESC
