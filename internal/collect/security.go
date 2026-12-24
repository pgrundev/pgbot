package collect

import (
	"context"
	_ "embed"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

//go:embed sql/security_relations.sql
var sqlSecurityRelations string

//go:embed sql/security_definer.sql
var sqlSecurityDefiner string

const sqlAPIRoles = "SELECT rolname FROM pg_roles, " + conn.OwnRow + " WHERE rolname IN ('anon', 'authenticated') ORDER BY rolname"

// security = what the roles of a web API (anon, authenticated) can reach past row
// level security, and SECURITY DEFINER functions that trust the caller's
// search_path. Catalog-only, so it works on an empty database.
type securityCollector struct{}

type apiRoleRow struct {
	Name string `db:"rolname"`
}

type securityRelationRow struct {
	Problem       string `db:"problem"` // exposed | no_policy | view
	Schema        string `db:"schema"`
	Name          string `db:"name"`
	Kind          string `db:"kind"`
	Forced        bool   `db:"forced"`
	Anon          string `db:"anon"`
	Authenticated string `db:"authenticated"`
	Total         int64  `db:"total"`
}

type securityDefinerRow struct {
	Schema        string `db:"schema"`
	Name          string `db:"name"`
	Arguments     string `db:"arguments"`
	PublicExecute bool   `db:"public_execute"`
	Total         int64  `db:"total"`
}

type securitySample struct {
	roles     []apiRoleRow
	relations []securityRelationRow
	definers  []securityDefinerRow
}

func (securityCollector) Name() string                     { return "security" }
func (securityCollector) Kind() Kind                       { return KindGauge }
func (securityCollector) Available(conn.Capabilities) bool { return true }

// Sample reads all or fails: half an answer would look like a clean one.
func (securityCollector) Sample(ctx context.Context, t *conn.Target, _ conn.Capabilities) (any, error) {
	var s securitySample
	var err error
	if s.roles, err = queryMany[apiRoleRow](ctx, t, sqlAPIRoles); err != nil {
		return nil, err
	}
	if len(s.roles) > 0 {
		if s.relations, err = queryMany[securityRelationRow](ctx, t, sqlSecurityRelations); err != nil {
			return nil, err
		}
	}
	if s.definers, err = queryMany[securityDefinerRow](ctx, t, sqlSecurityDefiner); err != nil {
		return nil, err
	}
	return s, nil
}

func (securityCollector) Assemble(c *model.Context, caps conn.Capabilities, s sampled, _ time.Duration, _ Options) {
	r, ok := s.A.(securitySample)
	if s.Err != nil || !ok {
		c.Security = &model.Security{Section: unavail(s.Err, "privileges and policies could not be read")}
		return
	}
	sec := &model.Security{Section: model.Section{Exactness: model.ExactnessScraped}}
	for _, role := range r.roles {
		sec.APIRoles = append(sec.APIRoles, role.Name)
	}
	kinds := map[string]string{"r": "table", "p": "partitioned table", "v": "view", "m": "materialized view"}
	for _, row := range r.relations {
		rel := model.SecuredRelation{Schema: row.Schema, Name: row.Name, Kind: kinds[row.Kind], Forced: row.Forced, Anon: row.Anon, Authenticated: row.Authenticated}
		switch row.Problem {
		case "exposed":
			sec.Exposed, sec.ExposedTotal = append(sec.Exposed, rel), row.Total
		case "no_policy":
			sec.NoPolicy, sec.NoPolicyTotal = append(sec.NoPolicy, rel), row.Total
		case "view":
			sec.OwnerViews, sec.OwnerViewsTotal = append(sec.OwnerViews, rel), row.Total
		}
	}
	for _, f := range r.definers {
		sec.Definers = append(sec.Definers, model.DefinerFunction{Schema: f.Schema, Name: f.Name, Arguments: f.Arguments, PublicExecute: f.PublicExecute})
		sec.DefinersTotal = f.Total
	}
	sec.Checks = securityChecks(len(sec.APIRoles) > 0, caps.VersionNum)
	c.Security = sec
}

// securityChecks says which findings this database can have at all.
func securityChecks(apiRoles bool, version int) []model.SecurityCheck {
	var out []model.SecurityCheck
	for _, id := range []string{"table_exposed_without_rls", "rls_without_policy", "view_bypasses_rls", "security_definer_search_path"} {
		c := model.SecurityCheck{Finding: id, State: model.CheckDone}
		switch {
		case id == "security_definer_search_path":
		case !apiRoles:
			c.State, c.Reason = model.CheckNotApplicable, "the roles anon and authenticated do not exist"
		case id == "view_bypasses_rls" && version < 150000:
			c.State, c.Reason = model.CheckNotApplicable, "before PostgreSQL 15 every view reads with its owner's rights, and no option changes that"
		}
		out = append(out, c)
	}
	return out
}
