-- SECURITY DEFINER functions and procedures without a search_path of their own: names
-- in them are looked up along the caller's path. Catalog only.
SELECT n.nspname AS schema,
       p.proname AS name,
       oidvectortypes(p.proargtypes) AS arguments,
       has_function_privilege('public', p.oid, 'EXECUTE') AS public_execute,
       count(*) OVER () AS total
FROM pg_proc p
JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE p.prosecdef
  AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
  AND NOT EXISTS (SELECT 1 FROM unnest(p.proconfig) s WHERE s LIKE 'search\_path=%')
  AND NOT EXISTS (SELECT 1 FROM pg_depend d
                  WHERE d.classid = 'pg_proc'::regclass AND d.objid = p.oid AND d.deptype = 'e')
ORDER BY public_execute DESC, 1, 2, 3
LIMIT 50;
