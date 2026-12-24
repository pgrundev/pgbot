package findings

import (
	"fmt"

	"github.com/pgrundev/pgbot/internal/model"
)

// securityFindings reports what the collector listed. The lists are empty where a
// check does not apply; Security.Checks says so.
func securityFindings(c *model.Context, add func(model.Finding)) {
	if c.Security == nil {
		return
	}
	exposedTables(c.Security, add)
	tablesWithoutPolicy(c.Security, add)
	ownerViews(c.Security, add)
	definerSearchPath(c.Security, add)
}

// all counts a list that may have been cut, and says how many are missing from it
// and the caveat for that.
func all(listed int, total int64) (n, unlisted int64, caveats []string) {
	n = max(total, int64(listed))
	if unlisted = n - int64(listed); unlisted > 0 {
		caveats = []string{fmt.Sprintf("There are %d in all; the first %d are listed.", n, listed)}
	}
	return n, unlisted, caveats
}

// reach says what the two roles may do with a relation.
func reach(r model.SecuredRelation) string {
	switch {
	case r.Anon == "":
		return "authenticated: " + r.Authenticated
	case r.Authenticated == "":
		return "anon: " + r.Anon
	}
	return "anon: " + r.Anon + "; authenticated: " + r.Authenticated
}

func exposedTables(s *model.Security, add func(model.Finding)) {
	if len(s.Exposed) == 0 {
		return
	}
	var ev, objs []string
	writable := 0
	for _, t := range s.Exposed {
		objs = append(objs, t.Schema+"."+t.Name)
		ev = append(ev, fmt.Sprintf("%s.%s — %s", t.Schema, t.Name, reach(t)))
		if t.AnonWrites() {
			writable++
		}
	}
	n, unlisted, cut := all(len(objs), s.ExposedTotal)
	sev, score, estimate := model.SeverityWarn, 70.0, fmt.Sprintf("%d table(s) open to everybody who can use these roles", n)
	if writable > 0 {
		sev, score = model.SeverityCritical, 95
		estimate = fmt.Sprintf("anon can write to %d of the listed tables", writable)
	}
	add(model.Finding{
		ID: "table_exposed_without_rls", Severity: sev, Objects: objs, Evidence: ev, Unlisted: unlisted,
		Title:       fmt.Sprintf("%d table(s) open to anon or authenticated without row level security", n),
		Detail:      "These roles have USAGE on the schema and a privilege on the table, and row level security is off, so nothing limits which rows they get. Where a web API such as PostgREST or Supabase serves this schema, anon is everybody who has the address and the public key.",
		Remediation: "For each table, decide who should see which rows. Write the policies, test them, then ALTER TABLE … ENABLE ROW LEVEL SECURITY. A table the API does not need: REVOKE the privileges from anon and authenticated (and from PUBLIC, if they come from there).",
		Caveats: append(cut,
			"Row level security without a policy hides every row from these roles: enabling it first stops the application."),
		Impact:     impact(model.DimRisk, score, estimate, "has_schema_privilege and has_table_privilege for the role, with pg_class.relrowsecurity = false"),
		Confidence: 0.9,
	})
}

func tablesWithoutPolicy(s *model.Security, add func(model.Finding)) {
	if len(s.NoPolicy) == 0 {
		return
	}
	var ev, objs []string
	for _, t := range s.NoPolicy {
		who := "only the owner and roles with BYPASSRLS get rows"
		if t.Forced {
			who = "forced for the owner too: only roles with BYPASSRLS get rows"
		}
		objs = append(objs, t.Schema+"."+t.Name)
		ev = append(ev, fmt.Sprintf("%s.%s — %s", t.Schema, t.Name, who))
	}
	n, unlisted, cut := all(len(objs), s.NoPolicyTotal)
	add(model.Finding{
		ID: "rls_without_policy", Severity: model.SeverityInfo, Objects: objs, Evidence: ev, Unlisted: unlisted,
		Title:       fmt.Sprintf("%d table(s) with row level security and no policy", n),
		Detail:      "With row level security on and no policy, PostgreSQL shows no row and accepts no new one, without an error on reading. Only superusers, roles with BYPASSRLS and normally the owner are exempt. That is safe, and it is right for tables only the server uses; for others the application sees an empty table.",
		Remediation: "If the application should read or write the table, add a policy with CREATE POLICY for exactly the rows it needs. If not, revoke the privileges it does not need and ignore this note for the table.",
		Caveats:     cut,
		Impact:      impact(model.DimRisk, 15, fmt.Sprintf("%d table(s) look empty to the application", n), "pg_class.relrowsecurity = true with no row in pg_policy"),
		Confidence:  1.0,
	})
}

func ownerViews(s *model.Security, add func(model.Finding)) {
	if len(s.OwnerViews) == 0 {
		return
	}
	var ev, objs []string
	for _, v := range s.OwnerViews {
		objs = append(objs, v.Schema+"."+v.Name)
		ev = append(ev, fmt.Sprintf("%s.%s — %s; %s", v.Schema, v.Name, v.Kind, reach(v)))
	}
	n, unlisted, cut := all(len(objs), s.OwnerViewsTotal)
	add(model.Finding{
		ID: "view_bypasses_rls", Severity: model.SeverityWarn, Objects: objs, Evidence: ev, Unlisted: unlisted,
		Title:       fmt.Sprintf("%d view(s) open to anon or authenticated read with their owner's rights", n),
		Detail:      "Without security_invoker a view reads its tables as the view's owner, so the policies for the caller are not applied. The owner is often also the owner of the tables, and then no policy applies at all. A materialized view holds rows its owner could read, and shows all of them.",
		Remediation: "For a view: check that the callers have the privileges and policies they need on its tables, then ALTER VIEW … SET (security_invoker = true). For a materialized view, which has no such option: REVOKE it from anon and authenticated, or move it to a schema the API does not serve.",
		Caveats: append(cut,
			"A view that shows only some columns or rows on purpose can be right as it is. pgbot does not read what the view selects."),
		Impact:     impact(model.DimRisk, 60, fmt.Sprintf("%d view(s) can show rows that policies hide", n), "pg_class.reloptions without security_invoker, and has_table_privilege for the role"),
		Confidence: 0.7,
	})
}

func definerSearchPath(s *model.Security, add func(model.Finding)) {
	if len(s.Definers) == 0 {
		return
	}
	var ev, objs []string
	public := 0
	for _, f := range s.Definers {
		who := "callable by roles it was granted to"
		if f.PublicExecute {
			who = "callable by every role"
			public++
		}
		obj := fmt.Sprintf("%s.%s(%s)", f.Schema, f.Name, f.Arguments)
		objs = append(objs, obj)
		ev = append(ev, obj+" — "+who)
	}
	n, unlisted, cut := all(len(objs), s.DefinersTotal)
	add(model.Finding{
		ID: "security_definer_search_path", Severity: model.SeverityWarn, Objects: objs, Evidence: ev, Unlisted: unlisted,
		Title:       fmt.Sprintf("%d SECURITY DEFINER function(s) without a fixed search_path", n),
		Detail:      "Such a function runs with its owner's rights but looks up names without a schema along the caller's search_path. A caller who can create objects in any schema, also in pg_temp, can put a table or function of the same name in front, and the function then uses it with the owner's rights.",
		Remediation: "Read the function, then fix the path to the schemas it needs, with pg_temp last: ALTER ROUTINE … SET search_path = app, pg_temp. Or write every name with its schema. Also REVOKE EXECUTE … FROM PUBLIC where not everybody should call it.",
		Caveats: append(cut,
			"A path that lacks a schema the function uses makes it fail: test it before production."),
		Impact:     impact(model.DimRisk, 55, fmt.Sprintf("%d of the listed functions can be called by every role", public), "pg_proc.prosecdef without search_path in proconfig"),
		Confidence: 0.8,
	})
}
