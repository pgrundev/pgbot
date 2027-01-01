---
id: rls_without_policy
severity: info
critical_when: ""
dimension: risk
object: relation
scope: schema
requires: [a role named anon or authenticated]
thresholds: []
related: [table_exposed_without_rls]
---

# rls_without_policy

**Severity:** info · **Dimension:** risk · **Object identity:** `schema.table` (see [configuration](../configuration.md)) · **Requires:** a role named `anon` or `authenticated`, as Supabase and many PostgREST setups have them. Without these roles the check is not applicable, which is not a pass: `security.checks` in `--json` says so

## What pgbot observed

Row level security is on for a table, and `pg_policy` has no policy for it. The evidence says
whether it is forced for the owner too. System schemas and tables of an extension are left out,
and at most 50 tables are listed.

## Why it matters

PostgreSQL then denies by default: `SELECT`, `UPDATE` and `DELETE` find no rows, and `INSERT`
fails. Only superusers, roles with `BYPASSRLS` and, unless it is forced, the owner are exempt.
Reading gives no error, so the application shows an empty list and nobody knows why.

This is safe, and it is right for a table that only the server uses. So it is a note.

## How to verify it yourself

```sql
-- READ-ONLY.
SELECT c.oid::regclass AS "table", c.relforcerowsecurity AS forced
FROM pg_class c
JOIN pg_namespace n ON n.oid = c.relnamespace
WHERE c.relkind IN ('r', 'p') AND c.relrowsecurity
  AND n.nspname !~ '^pg_' AND n.nspname <> 'information_schema'
  AND NOT EXISTS (SELECT 1 FROM pg_policy p WHERE p.polrelid = c.oid)
ORDER BY 1;
```

## How to fix it

PGBot changes nothing. If the application should use the table, add a policy for exactly the
rows it needs, and have it reviewed:

```sql
CREATE POLICY own_invoices ON public.invoices FOR SELECT TO authenticated
  USING (customer_id = current_setting('request.jwt.claims', true)::json ->> 'sub');
```

Do not turn row level security off to make rows appear: that opens the table to every role
with a privilege on it.

## When to ignore it

Only the server uses the table, with a role that bypasses row level security. A pattern covers
the schemas a provider manages, such as `auth.*`:

```toml
[[ignore]]
finding = "rls_without_policy"
object  = "auth.*"
reason  = "managed by the provider; the application never reads it"
```

## What pgbot cannot see

- Whether the application reads the table at all.
- A table whose policies are all `RESTRICTIVE`, or for another role or command: it has a policy,
  so it is not listed, but the application can still get no rows.

## Related

- [table_exposed_without_rls](table_exposed_without_rls.md) — the opposite: every row is open.
