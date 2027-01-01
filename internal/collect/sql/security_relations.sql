-- What the API roles anon and authenticated can reach past row level security.
-- The has_*_privilege functions count grants to PUBLIC and through inherited
-- roles. A relation is reachable only with USAGE on its schema, so the schemas are
-- decided first and most of a large catalog is never looked at. Catalog only.
WITH api AS MATERIALIZED (
  SELECT oid, rolname FROM pg_roles WHERE rolname IN ('anon', 'authenticated')
), relations AS MATERIALIZED (
  SELECT c.oid, c.relnamespace, n.nspname, c.relname, c.relkind, c.relrowsecurity, c.relforcerowsecurity
  FROM pg_class c
  JOIN pg_namespace n ON n.oid = c.relnamespace
  WHERE n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
    AND (
      c.relkind IN ('r', 'p')
      -- security_invoker came with PostgreSQL 15. A materialized view has no such
      -- option: whoever may read it reads every row that is stored in it.
      OR (current_setting('server_version_num')::int >= 150000 AND (c.relkind = 'm' OR (c.relkind = 'v'
        AND NOT EXISTS (SELECT 1 FROM pg_options_to_table(c.reloptions) o
                        WHERE o.option_name = 'security_invoker' AND o.option_value::boolean))))
    )
    AND NOT EXISTS (SELECT 1 FROM pg_depend d
                    WHERE d.classid = 'pg_class'::regclass AND d.objid = c.oid AND d.deptype = 'e')
), usable AS MATERIALIZED (
  SELECT n.oid AS nsp, api.oid AS role, api.rolname
  FROM pg_namespace n CROSS JOIN api
  WHERE has_schema_privilege(api.oid, n.oid, 'USAGE')
), granted AS (
  SELECT r.oid, u.rolname,
         array_remove(ARRAY[ -- the first three also hold for a grant on one column
           CASE WHEN has_any_column_privilege(u.role, r.oid, 'SELECT') THEN 'SELECT' END,
           CASE WHEN r.relkind <> 'm' AND has_any_column_privilege(u.role, r.oid, 'INSERT') THEN 'INSERT' END,
           CASE WHEN r.relkind <> 'm' AND has_any_column_privilege(u.role, r.oid, 'UPDATE') THEN 'UPDATE' END,
           CASE WHEN r.relkind <> 'm' AND has_table_privilege(u.role, r.oid, 'DELETE') THEN 'DELETE' END,
           CASE WHEN r.relkind IN ('r', 'p') AND has_table_privilege(u.role, r.oid, 'TRUNCATE') THEN 'TRUNCATE' END
         ], NULL) AS privileges
  FROM relations r
  JOIN usable u ON u.nsp = r.relnamespace
  WHERE NOT r.relrowsecurity
), reached AS (
  SELECT oid,
         coalesce(max(array_to_string(privileges, ', ')) FILTER (WHERE rolname = 'anon'), '') AS anon,
         coalesce(max(array_to_string(privileges, ', ')) FILTER (WHERE rolname = 'authenticated'), '') AS authenticated
  FROM granted
  WHERE cardinality(privileges) > 0
  GROUP BY oid
), listed AS (
  SELECT CASE WHEN r.relkind IN ('r', 'p') THEN 'exposed' ELSE 'view' END AS problem,
         r.nspname, r.relname, r.relkind, false AS forced, g.anon, g.authenticated
  FROM relations r JOIN reached g USING (oid)
  UNION ALL
  SELECT 'no_policy', r.nspname, r.relname, r.relkind, r.relforcerowsecurity, '', ''
  FROM relations r
  WHERE r.relrowsecurity AND NOT EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = r.oid)
), ranked AS (
  SELECT *, count(*) OVER (PARTITION BY problem) AS total,
         -- What anon can write to comes first, so the limit never cuts it off.
         row_number() OVER (PARTITION BY problem ORDER BY anon IN ('', 'SELECT'), nspname, relname) AS rank
  FROM listed
)
SELECT problem, nspname AS schema, relname AS name, relkind::text AS kind, forced, anon, authenticated, total
FROM ranked
WHERE rank <= 50
ORDER BY problem, rank;
