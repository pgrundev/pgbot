package findings

import (
	"strings"
	"testing"

	"github.com/pgrundev/pgbot/internal/model"
)

func TestSecurityFindings(t *testing.T) {
	ok := model.Section{Exactness: model.ExactnessScraped}
	table := func(name, anon, authenticated string) model.SecuredRelation {
		return model.SecuredRelation{Schema: "public", Name: name, Kind: "table", Anon: anon, Authenticated: authenticated}
	}
	view := model.SecuredRelation{Schema: "public", Name: "totals", Kind: "materialized view", Anon: "SELECT"}
	for name, c := range map[string]struct {
		sec      *model.Security
		id, sev  string
		object   string
		evidence string
	}{
		"read only":   {&model.Security{Exposed: []model.SecuredRelation{table("a", "SELECT", "SELECT, INSERT")}}, "table_exposed_without_rls", "warn", "public.a", "anon: SELECT; authenticated: SELECT, INSERT"},
		"anon writes": {&model.Security{Exposed: []model.SecuredRelation{table("a", "INSERT", ""), table("b", "SELECT", "")}}, "table_exposed_without_rls", "critical", "public.a", "anon: INSERT"},
		"no policy":   {&model.Security{NoPolicy: []model.SecuredRelation{{Schema: "public", Name: "a", Kind: "table", Forced: true}}}, "rls_without_policy", "info", "public.a", "forced for the owner too"},
		"view":        {&model.Security{OwnerViews: []model.SecuredRelation{view}}, "view_bypasses_rls", "warn", "public.totals", "materialized view; anon: SELECT"},
		"definer":     {&model.Security{Definers: []model.DefinerFunction{{Schema: "app", Name: "f", Arguments: "integer, text", PublicExecute: true}}}, "security_definer_search_path", "warn", "app.f(integer, text)", "callable by every role"},
	} {
		c.sec.Section = ok
		fs := Compute(&model.Context{Security: c.sec, Queries: &model.Queries{Enabled: true}})
		if len(fs) != 1 || fs[0].ID != c.id || fs[0].Severity != c.sev || fs[0].Category != model.CategorySecurity {
			t.Fatalf("%s: %+v", name, fs)
		}
		f := fs[0]
		if len(f.Objects) != len(f.Evidence) || f.Objects[0] != c.object || !StableObject(f.Objects[0]) || !strings.HasSuffix(f.Evidence[0], c.evidence) && !strings.Contains(f.Evidence[0], c.evidence) {
			t.Errorf("%s: %q %q", name, f.Objects, f.Evidence)
		}
		if m, _ := MetaFor(f.ID); m.ObjectClass != FindingObjectClass(f) || m.Dimension != f.Impact.Dimension || !IsSchemaScoped(f.ID) {
			t.Errorf("%s: does not match the catalog", name)
		}
	}
	f := has(Compute(&model.Context{Security: &model.Security{Section: ok, Exposed: []model.SecuredRelation{table("a", "INSERT", ""), table("b", "SELECT", "")}}}), "table_exposed_without_rls")
	if f == nil || strings.Join(f.RowSeverities, " ") != "critical warn" {
		t.Errorf("each table has its own severity: %+v", f)
	}
	// A cut list says how many there are.
	f = has(Compute(&model.Context{Security: &model.Security{Section: ok, Exposed: []model.SecuredRelation{table("a", "SELECT", "")}, ExposedTotal: 312}}), "table_exposed_without_rls")
	if f == nil || f.Unlisted != 311 || !strings.HasPrefix(f.Title, "312 table(s)") || !strings.Contains(strings.Join(f.Caveats, " "), "312 in all; the first 1 are listed") {
		t.Errorf("%+v", f)
	}
	if fs := Compute(&model.Context{Queries: &model.Queries{Enabled: true}, Security: &model.Security{Section: model.Section{Exactness: model.ExactnessUnavailable}}}); len(fs) != 0 {
		t.Errorf("nothing was read: %+v", fs)
	}
}
