---
id: view_bypasses_rls
severity: warn
critical_when: ""
dimension: risk
object: relation
scope: schema
requires: [PG15+, a role named anon or authenticated]
thresholds: []
related: [table_exposed_without_rls, security_definer_search_path]
---

# view_bypasses_rls

**Severity:** warn · **Dimension:** risk · **Object identity:** `schema.table` (see [configuration](../configuration.md)) · **Requires:** PostgreSQL 15 or later, and a role named `anon` or `authenticated`, as Supabase and many PostgREST setups have them. Without these roles the check is not applicable, which is not a pass: `security.checks` in `--json` says so

## What pgbot observed

`anon` or `authenticated` can use a view, and the view is one of these:

- A **view** without `security_invoker = true`. It reads its tables with its owner's rights.
- A **materialized view**. It has no such option. Its rows were read with its owner's rights
  when it was refreshed, and everybody with `SELECT` sees all of them.

System schemas and views that belong to an extension are left out, and at most 50 are listed.

## Why it matters

Row level security applies to the role that reads the table. Through such a view that role is
the owner of the view, not the visitor. Often it also owns the tables, and then no policy
applies at all. So a view can show every row of a table whose policies are correct.

## How to verify it yourself

```sql
-- READ-ONLY. On PostgreSQL 14 no view has the option, so all are listed.
SELECT r.rolname AS role, c.oid::regclass AS view,
       CASE c.relkind WHEN 'm' THEN 'materialized view' ELSE 'view' END AS kind,
       pg_get_userbyid(c.relowner) AS reads_as
FROM pg_roles r
CROSS JOIN pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE r.rolname IN ('anon', 'authenticated')
  AND c.relkind IN ('v', 'm')
  AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
  AND has_schema_privilege(r.oid, n.oid, 'USAGE')
  AND has_any_column_privilege(r.oid, c.oid, 'SELECT')
  AND NOT EXISTS (SELECT 1 FROM pg_options_to_table(c.reloptions) o
                  WHERE o.option_name = 'security_invoker' AND o.option_value::boolean)
ORDER BY 1, 2;
```

## How to fix it

PGBot changes nothing. Read what the view selects before you change it.

- **A view.** From then on the callers need their own privileges and policies on its tables:

  ```sql
  ALTER VIEW public.order_totals SET (security_invoker = true);
  ```

- **A materialized view.** Take it away from the API, and serve it through a function or a view
  that filters the rows:

  ```sql
  REVOKE ALL ON public.sales_by_customer FROM anon, authenticated;
  ```

## When to ignore it

The view is meant to show chosen columns or rows to everybody, and somebody has read it for that:

```toml
[[ignore]]
finding = "view_bypasses_rls"
object  = "public.product_catalog"
reason  = "public columns only; reviewed"
expires = "2027-01-01"
```

## What pgbot cannot see

- **What the view shows.** It can read tables without policies, or filter the rows itself. Then
  nothing is bypassed. That is why the confidence is 0.7.
- **PostgreSQL 14 and older.** Every view there reads with its owner's rights and none can be
  changed, so the check is not applicable, for materialized views too. The report lists it
  under "not checked", and the query above names the views to review.
- **A view in a view.** Each is judged by itself.

## Related

- [table_exposed_without_rls](table_exposed_without_rls.md) — the table itself is open.
- [security_definer_search_path](security_definer_search_path.md) — functions with their owner's
  rights.
