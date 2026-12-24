---
id: table_exposed_without_rls
severity: warn
critical_when: "anon can write to one of the tables"
dimension: risk
object: relation
scope: schema
requires: [a role named anon or authenticated]
thresholds: []
related: [rls_without_policy, view_bypasses_rls]
---

# table_exposed_without_rls

**Severity:** warn, critical when anon can write to one of the tables · **Dimension:** risk · **Object identity:** `schema.table` (see [configuration](../configuration.md)) · **Requires:** a role named `anon` or `authenticated`, as Supabase and many PostgREST setups have them. Without these roles the check is not applicable, which is not a pass: `security.checks` in `--json` says so

## What pgbot observed

All of these are true for a table or a partition:

- `anon` or `authenticated` has `USAGE` on its schema.
- The same role has `SELECT`, `INSERT`, `UPDATE`, `DELETE` or `TRUNCATE` on the table, or one of
  the first three on a single column. Grants to `PUBLIC` and through inherited roles count.
- Row level security is off.

System schemas and tables that belong to an extension are left out. At most 50 tables are
listed, first those that `anon` can write to. A partition is listed by itself, because the
policies of its parent do not apply to a statement that names the partition.

## Why it matters

A web API logs in as one of these roles for every visitor. `anon` is everybody who has the
address and the public key, and that key is in the web page. Without row level security a
privilege on the table is a privilege on all rows: every customer's data can be read, and with
a write privilege changed or deleted.

## How to verify it yourself

```sql
-- READ-ONLY. Tables without row level security that one of the two roles can use.
SELECT r.rolname AS role, c.oid::regclass AS "table",
       has_any_column_privilege(r.oid, c.oid, 'SELECT') AS can_read,
       has_any_column_privilege(r.oid, c.oid, 'INSERT, UPDATE')
         OR has_table_privilege(r.oid, c.oid, 'DELETE, TRUNCATE') AS can_write
FROM pg_roles r
CROSS JOIN pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE r.rolname IN ('anon', 'authenticated')
  AND c.relkind IN ('r', 'p') AND NOT c.relrowsecurity
  AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
  AND has_schema_privilege(r.oid, n.oid, 'USAGE')
  AND (has_any_column_privilege(r.oid, c.oid, 'SELECT, INSERT, UPDATE')
       OR has_table_privilege(r.oid, c.oid, 'DELETE, TRUNCATE'))
ORDER BY 1, 2;
```

## How to fix it

PGBot changes nothing. Decide for each table, and let a second person read the policies.

1. **The application needs the table.** Policies first, then the switch, in one transaction.
   Without a policy the table looks empty to the application:

   ```sql
   BEGIN;
   CREATE POLICY own_orders ON public.orders FOR SELECT TO authenticated
     USING (customer_id = current_setting('request.jwt.claims', true)::json ->> 'sub');
   ALTER TABLE public.orders ENABLE ROW LEVEL SECURITY;
   COMMIT;
   ```

   The expression is an example; it depends on how your API passes the user. Index the column
   the policy compares. `ALTER TABLE` waits for running statements and blocks new ones, so set
   a `lock_timeout`.

2. **The application does not need it.** Take the privileges away, also from `PUBLIC` when
   they come from there:

   ```sql
   REVOKE ALL ON public.orders FROM anon, authenticated;
   ```

New tables get the same grants again where `ALTER DEFAULT PRIVILEGES` gives them.

## When to ignore it

The table holds nothing but public data, and the roles can only read it:

```toml
[[ignore]]
finding = "table_exposed_without_rls"
object  = "public.countries"
reason  = "public list; anon has SELECT only"
expires = "2027-01-01"
```

The severity is that of the worst table found, also when that one is ignored and others remain.

## What pgbot cannot see

- **Whether the schema is served at all.** An API usually serves only some schemas. A role that
  nobody can log in as or switch to reaches nothing.
- **Other role names.** Only `anon` and `authenticated` are checked.
- **Roles they can switch to.** Only inherited privileges count, not what `SET ROLE` would give.
- **Whether a policy is right.** A table with a policy `USING (true)` is not reported.
- **Foreign tables**, which cannot have row level security, and functions that return rows.

## Related

- [rls_without_policy](rls_without_policy.md) — the opposite: nobody gets a row.
- [view_bypasses_rls](view_bypasses_rls.md) — a view can show what the policies hide.
