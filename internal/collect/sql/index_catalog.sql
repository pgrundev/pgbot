-- Full identity of every index on the 30 largest tables, for the index advisor.
-- Two indexes are interchangeable only when method, keys, sort options, operator
-- classes, collations, predicate and payload all allow it, so all are read.
SELECT n.nspname AS schema, t.relname AS "table", i.relname AS "index", am.amname AS method,
       (SELECT array_agg(pg_get_indexdef(x.indexrelid, k, true) ORDER BY k)
          FROM generate_series(1, x.indnkeyatts) k)                              AS keys,
       (SELECT array_agg(CASE x.indoption[k - 1] WHEN 1 THEN 'DESC NULLS LAST' WHEN 2 THEN 'NULLS FIRST'
                                                 WHEN 3 THEN 'DESC' ELSE '' END ORDER BY k)
          FROM generate_series(1, x.indnkeyatts) k)                              AS options,
       (SELECT array_agg(CASE WHEN o.opcdefault THEN '' ELSE o.opcname::text END ORDER BY k)
          FROM generate_series(1, x.indnkeyatts) k
          JOIN pg_opclass o ON o.oid = x.indclass[k - 1])                        AS opclasses,
       (SELECT array_agg(CASE WHEN x.indcollation[k - 1] = 0 OR x.indcollation[k - 1] = a.attcollation
                              THEN '' ELSE coalesce(co.collname::text, '') END ORDER BY k)
          FROM generate_series(1, x.indnkeyatts) k
          LEFT JOIN pg_attribute a ON a.attrelid = x.indrelid AND a.attnum = x.indkey[k - 1] AND a.attnum <> 0
          LEFT JOIN pg_collation co ON co.oid = x.indcollation[k - 1])           AS collations,
       coalesce((SELECT array_agg(pg_get_indexdef(x.indexrelid, k, true) ORDER BY k)
          FROM generate_series(x.indnkeyatts + 1, x.indnatts) k), '{}')          AS include,
       coalesce(pg_get_expr(x.indpred, x.indrelid, true), '')                    AS predicate,
       (x.indexprs IS NOT NULL)                                                  AS is_expression,
       x.indisunique AS is_unique, x.indisprimary AS is_primary, x.indisreplident AS is_replident,
       -- What needs the index: a constraint, or the partitioned index it is a part of.
       coalesce((SELECT min(c.conname::text) FROM pg_constraint c WHERE c.conindid = x.indexrelid),
                (SELECT 'partitioned index ' || h.inhparent::regclass FROM pg_inherits h WHERE h.inhrelid = x.indexrelid), '') AS constraint_name,
       (x.indisvalid AND x.indisready)                                           AS is_valid,
       coalesce(s.idx_scan, 0)                                                   AS scans,
       (to_jsonb(s) ->> 'last_idx_scan')::timestamptz                            AS last_scan,
       pg_relation_size(x.indexrelid)                                            AS bytes,
       pg_get_indexdef(x.indexrelid)                                             AS definition
FROM (SELECT relid FROM pg_stat_user_tables ORDER BY pg_total_relation_size(relid) DESC LIMIT 30) big
JOIN pg_index x ON x.indrelid = big.relid
JOIN pg_class i ON i.oid = x.indexrelid
JOIN pg_class t ON t.oid = x.indrelid
JOIN pg_namespace n ON n.oid = t.relnamespace
JOIN pg_am am ON am.oid = i.relam
LEFT JOIN pg_stat_user_indexes s ON s.indexrelid = x.indexrelid
ORDER BY bytes DESC, 1, 3
LIMIT 201;
