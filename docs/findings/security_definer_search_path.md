---
id: security_definer_search_path
severity: warn
critical_when: ""
dimension: risk
object: relation
scope: schema
requires: []
thresholds: []
related: [view_bypasses_rls]
---

# security_definer_search_path

**Severity:** warn · **Dimension:** risk · **Object identity:** `schema.function(argument types)` (see [configuration](../configuration.md)) · **Requires:** nothing

## What pgbot observed

A function or procedure is `SECURITY DEFINER` and has no `search_path` setting of its own. The
evidence says whether every role may call it. System schemas and functions that belong to an
extension are left out, and at most 50 are listed.

## Why it matters

The function runs with its owner's rights, but names without a schema in it are looked up along
the **caller's** `search_path`. A caller who can create objects somewhere puts a table, function
or operator of the same name in front, and the function uses it with the owner's rights. Every
role that may create temporary tables has such a place: `pg_temp` comes first for tables unless
the path names it.

## How to verify it yourself

```sql
-- READ-ONLY.
SELECT p.oid::regprocedure AS function,
       pg_get_userbyid(p.proowner) AS runs_as,
       has_function_privilege('public', p.oid, 'EXECUTE') AS everybody_may_call_it
FROM pg_proc p
JOIN pg_namespace n ON n.oid = p.pronamespace
WHERE p.prosecdef
  AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
  AND NOT EXISTS (SELECT 1 FROM unnest(p.proconfig) s WHERE s LIKE 'search\_path=%')
ORDER BY 1;
```

## How to fix it

PGBot changes nothing. Read the function first: a path without a schema it uses makes it fail.
Name the schemas it needs, only such where untrusted roles cannot create objects, and `pg_temp`
last:

```sql
ALTER FUNCTION app.close_account(bigint) SET search_path = app, pg_temp;
REVOKE EXECUTE ON FUNCTION app.close_account(bigint) FROM PUBLIC;  -- if not everybody should call it
```

`ALTER ROUTINE` does the same for functions and procedures. A migration that replaces the
function with `CREATE OR REPLACE` must repeat the setting, or it is lost.

## When to ignore it

Every name in the function has a schema, operators included, and somebody has checked that. The
object is the function with its argument types, as the evidence shows it:

```toml
[[ignore]]
finding = "security_definer_search_path"
object  = "app.close_account(bigint)"
reason  = "all names are qualified; reviewed"
expires = "2027-01-01"
```

## What pgbot cannot see

- **The body of the function.** pgbot does not read it, so it cannot tell whether every name has
  a schema. A body in the SQL-standard form (`BEGIN ATOMIC`) has its names fixed when it is
  created and is listed all the same.
- **Whether a fixed path is a good one.** A path with a schema everybody can create in, such as
  `public` on databases from before PostgreSQL 15, is not reported.

## Related

- [view_bypasses_rls](view_bypasses_rls.md) — views with their owner's rights.
