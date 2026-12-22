// Package advisor is pgbot's evidential index advisor (B1). It NEVER guesses:
// candidate indexes are generated deterministically in Go by reading the
// planner's own scan filters, join conditions and sort keys, then each candidate is VALIDATED against
// PostgreSQL — created HYPOTHETICALLY with hypopg (nothing is built on disk),
// re-planned, and surfaced only if the planner actually switches to it and the
// estimated cost drops. "The advisor proposes; PostgreSQL's planner validates."
//
// Safety (see §0): every statement runs inside a READ ONLY transaction; the only
// query form used is EXPLAIN (GENERIC_PLAN) — plans a normalized pg_stat_statements
// query WITHOUT values and WITHOUT executing it (PG16+). The executing variant of
// EXPLAIN (the one that runs the query) is never used — the tree-wide CI guard
// forbids it. hypopg indexes live in backend memory and are dropped by hypopg_reset.
// pgbot never runs the inspected query itself.
package advisor

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// Candidate is a proposed index: a table and an ordered column list.
type Candidate struct {
	Schema  string
	Table   string
	Columns []string // equality columns first, then sort or range columns
	// Order is the sort direction of each column ("DESC", "ASC NULLS FIRST", ...),
	// aligned with Columns; "" or missing means the default. Only columns taken
	// from a sort key carry one.
	Order []string
}

func (c Candidate) order(i int) string {
	if i < len(c.Order) {
		return c.Order[i]
	}
	return ""
}

// DDL renders the CREATE INDEX statement (schema-qualified, quoted identifiers).
func (c Candidate) DDL() string {
	cols := make([]string, len(c.Columns))
	for i, col := range c.Columns {
		cols[i] = quoteIdent(col)
		if o := c.order(i); o != "" {
			cols[i] += " " + o
		}
	}
	return fmt.Sprintf("CREATE INDEX ON %s.%s (%s)", quoteIdent(c.Schema), quoteIdent(c.Table), strings.Join(cols, ", "))
}

// key uniquely identifies a candidate for dedup.
func (c Candidate) key() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s.%s(", c.Schema, c.Table)
	for i, col := range c.Columns {
		fmt.Fprintf(&b, "%q%s,", col, c.order(i))
	}
	return b.String() + ")"
}

// Recommendation is a candidate the planner confirmed it would use.
type Recommendation struct {
	Candidate  Candidate `json:"-"`
	IndexDDL   string    `json:"index"`
	Schema     string    `json:"schema"`
	Table      string    `json:"table"`
	Columns    []string  `json:"columns"`
	QueryID    int64     `json:"queryid"`
	QueryText  string    `json:"query"` // scrubbed, normalized ($1)
	Calls      int64     `json:"calls"`
	SharePct   float64   `json:"db_time_pct"`
	CostBefore float64   `json:"cost_before"`
	CostAfter  float64   `json:"cost_after"`
	// EstimatedBytes is hypopg's size estimate for the index that would be built.
	EstimatedBytes int64 `json:"estimated_bytes"`
	// Confidence is capped: a recommendation is a planner ESTIMATE over cost, not a
	// measurement, so it never asserts. Caveats carry the load-bearing "but…".
	Confidence float64  `json:"confidence"`
	Caveats    []string `json:"caveats,omitempty"`
}

// ImprovementPct is the estimated total-cost reduction, 0..100.
func (r Recommendation) ImprovementPct() float64 {
	if r.CostBefore <= 0 {
		return 0
	}
	return (r.CostBefore - r.CostAfter) / r.CostBefore * 100
}

// ---- pure plan analysis (unit-tested without a database) ----

// planNode is the subset of an EXPLAIN (FORMAT JSON) node we read.
type planNode struct {
	NodeType     string     `json:"Node Type"`
	RelationName string     `json:"Relation Name"`
	Schema       string     `json:"Schema"`
	Alias        string     `json:"Alias"`
	Filter       string     `json:"Filter"`
	IndexCond    string     `json:"Index Cond"`
	RecheckCond  string     `json:"Recheck Cond"`
	HashCond     string     `json:"Hash Cond"`
	MergeCond    string     `json:"Merge Cond"`
	JoinFilter   string     `json:"Join Filter"`
	SortKey      []string   `json:"Sort Key"`
	IndexName    string     `json:"Index Name"`
	TotalCost    float64    `json:"Total Cost"`
	Plans        []planNode `json:"Plans"`
}

// explainRoot is the top-level array element of EXPLAIN (FORMAT JSON).
type explainRoot struct {
	Plan planNode `json:"Plan"`
}

// parsePlan decodes EXPLAIN (FORMAT JSON) output into the root plan node.
func parsePlan(js []byte) (planNode, error) {
	var roots []explainRoot
	if err := json.Unmarshal(js, &roots); err != nil {
		return planNode{}, err
	}
	if len(roots) == 0 {
		return planNode{}, fmt.Errorf("empty EXPLAIN output")
	}
	return roots[0].Plan, nil
}

// planCost returns the root node's estimated total cost.
func planCost(root planNode) float64 { return root.TotalCost }

// walk visits every node depth-first.
func walk(n planNode, fn func(planNode)) {
	fn(n)
	for _, c := range n.Plans {
		walk(c, fn)
	}
}

// systemSchemas are never index-advised.
var systemSchemas = map[string]bool{"pg_catalog": true, "information_schema": true, "pg_toast": true}

// A column as the planner prints it: optionally qualified, optionally quoted,
// optionally wrapped in the no-op varchar→text cast. Any other expression around
// a column does not match, so it never becomes a candidate.
const (
	reIdent  = `(?:"(?:[^"]|"")+"|[A-Za-z_\x80-\x{10FFFF}][A-Za-z0-9_$\x80-\x{10FFFF}]*)`
	reColumn = `(?:(` + reIdent + `)\.)?(` + reIdent + `)`
	reCol    = `(?:` + reColumn + `|\(` + reColumn + `\)::text)`
	reParam  = `\(?\$\d+`
)

var (
	reEqCol    = regexp.MustCompile(`(?:^|[( ])` + reCol + `\s*=\s*(?:ANY\s*)?\(?` + reParam)
	reRangeCol = regexp.MustCompile(`(?:^|[( ])` + reCol + `\s*(?:<=|>=|<|>)\s*` + reParam)
	reJoinEq   = regexp.MustCompile(`\(` + reCol + ` = ` + reCol + `\)`)
	reSortKey  = regexp.MustCompile(`^` + reCol + `(?: (DESC|ASC))?(?: (NULLS (?:FIRST|LAST)))?$`)
)

// colRef picks the qualifier and name out of one reCol match.
func colRef(m []string) (qual, name string) {
	if m[1] == "" { // the ::text form
		return unquoteIdent(m[2]), unquoteIdent(m[3])
	}
	return unquoteIdent(m[0]), unquoteIdent(m[1])
}

func unquoteIdent(s string) string {
	if len(s) >= 2 && s[0] == '"' {
		return strings.ReplaceAll(s[1:len(s)-1], `""`, `"`)
	}
	return s
}

// candidatesFromPlan extracts index candidates from every table scan that reads
// rows it then throws away, plus the join columns of sequentially scanned
// tables. A scan already using an index counts too: a query with ORDER BY … LIMIT
// often walks an index on the sort column and filters row by row, which is the
// same missing index as a Seq Scan with a filter. (pg_stat_statements turns
// LIMIT 20 into LIMIT $n and a generic plan then assumes a tenth of the rows, so
// this shape is common here even where the real execution scans the table.)
//
// Extraction is heuristic on purpose — hypopg validation is the safety net, so a
// useless candidate never gets recommended. Complex filters yield nothing rather
// than junk DDL.
func candidatesFromPlan(root planNode) []Candidate {
	var out []Candidate
	seen := map[string]bool{}
	add := func(n planNode, cols []string) {
		// PostgreSQL emits Schema only for a VERBOSE plan. Without it there is
		// no safe way to distinguish same-named relations resolved by search_path.
		if n.RelationName == "" || n.Schema == "" || systemSchemas[n.Schema] || len(cols) == 0 {
			return
		}
		c := Candidate{Schema: n.Schema, Table: n.RelationName, Columns: cols}
		if !seen[c.key()] {
			seen[c.key()] = true
			out = append(out, c)
		}
	}
	walk(root, func(n planNode) {
		if n.Filter == "" {
			return
		}
		switch n.NodeType {
		case "Seq Scan", "Index Scan", "Index Only Scan", "Bitmap Heap Scan":
			// The index condition is already selective; keep its columns in front.
			add(n, filterColumns(n.IndexCond+" "+n.RecheckCond+" "+n.Filter))
		}
	})
	// Join columns of a table read in full.
	walk(root, func(j planNode) {
		cond := j.HashCond + j.MergeCond + j.JoinFilter
		if cond == "" {
			return
		}
		walkJoinSide(j, func(n planNode) {
			if n.NodeType != "Seq Scan" {
				return
			}
			cols := joinColumns(cond, n.Alias)
			for _, c := range filterColumns(n.Filter) {
				cols = appendNew(cols, c)
			}
			if len(joinColumns(cond, n.Alias)) > 0 {
				add(n, capCols(cols))
			}
		})
	})
	return out
}

// walkJoinSide visits the scans directly under a join, not those of a nested join.
func walkJoinSide(j planNode, fn func(planNode)) {
	for _, c := range j.Plans {
		if c.HashCond+c.MergeCond+c.JoinFilter != "" || c.NodeType == "Nested Loop" {
			continue
		}
		fn(c)
		walkJoinSide(c, fn)
	}
}

// joinColumns returns alias's columns in "(a.x = b.y)" join conditions.
func joinColumns(cond, alias string) []string {
	var cols []string
	for _, m := range reJoinEq.FindAllStringSubmatch(cond, -1) {
		lq, lc := colRef(m[1:5])
		rq, rc := colRef(m[5:9])
		if lq == rq {
			continue
		}
		if lq == alias {
			cols = appendNew(cols, lc)
		} else if rq == alias {
			cols = appendNew(cols, rc)
		}
	}
	return cols
}

// maxIndexCols caps composite width — beyond a few columns the planner rarely
// benefits and the candidate stops being reviewable.
const maxIndexCols = 4

func capCols(cols []string) []string { return cols[:min(len(cols), maxIndexCols)] }

func appendNew(cols []string, c string) []string {
	for _, have := range cols {
		if have == c {
			return cols
		}
	}
	return append(cols, c)
}

// filterColumns pulls candidate columns from a scan filter: equality columns
// (col = $N, col = ANY ($N)) first, in first-seen order, then range columns,
// deduped. Only bare columns are taken — a filter over an expression or function
// yields nothing (we won't propose an index we can't express safely).
func filterColumns(filter string) []string {
	eq, rng := predicateColumns(filter)
	for _, c := range rng {
		eq = appendNew(eq, c)
	}
	return capCols(eq)
}

func predicateColumns(filter string) (eq, rng []string) {
	pick := func(re *regexp.Regexp) (cols []string) {
		for _, m := range re.FindAllStringSubmatch(filter, -1) {
			if _, c := colRef(m[1:5]); c != "" && !isNoiseIdent(c) {
				cols = appendNew(cols, c)
			}
		}
		return cols
	}
	return pick(reEqCol), pick(reRangeCol)
}

// withSortKey extends an equality candidate with the sort the plan still does on
// top of it, so the index can deliver rows in order and the sort (and, under a
// LIMIT, most of the reading) disappears. ok is false when the plan has no such
// sort or its keys are not plain columns of the same table.
func (c Candidate) withSortKey(plan planNode) (Candidate, bool) {
	var keys []string
	alias, scans, eq := "", 0, []string(nil)
	walk(plan, func(n planNode) {
		if strings.Contains(n.NodeType, "Sort") && len(n.SortKey) > 0 && keys == nil {
			keys = n.SortKey
		}
		if n.RelationName != "" {
			scans++
			if n.RelationName == c.Table && n.Schema == c.Schema {
				alias = n.Alias
				eq, _ = predicateColumns(n.IndexCond + " " + n.RecheckCond + " " + n.Filter)
			}
		}
	})
	if len(keys) == 0 || alias == "" {
		return c, false
	}
	out := Candidate{Schema: c.Schema, Table: c.Table}
	// Only equality columns can stand before a sort column: after a range the
	// index no longer returns rows in sort order.
	for _, col := range c.Columns {
		for _, e := range eq {
			if col == e {
				out.Columns, out.Order = append(out.Columns, col), append(out.Order, "")
			}
		}
	}
	added := false
	for _, k := range keys {
		m := reSortKey.FindStringSubmatch(k)
		if m == nil {
			return c, false
		}
		qual, col := colRef(m[1:5])
		if qual != alias && (qual != "" || scans > 1) {
			return c, false
		}
		if n := len(out.Columns); n == len(appendNew(out.Columns, col)) {
			continue // fixed by an equality; it does not affect the order
		}
		out.Columns = append(out.Columns, col)
		out.Order = append(out.Order, strings.TrimSpace(m[5]+" "+m[6]))
		added = true
	}
	return out, added && len(out.Columns) <= maxIndexCols
}

// isNoiseIdent rejects SQL keywords that the regex can catch as "columns".
func isNoiseIdent(s string) bool {
	switch strings.ToLower(s) {
	case "and", "or", "not", "null", "true", "false", "is", "in", "any", "all":
		return true
	}
	return false
}

// usesIndex reports whether any node in the plan uses an index of the given name
// (an Index Scan / Index Only Scan / Bitmap Index Scan on the hypothetical index).
func usesIndex(root planNode, indexName string) bool {
	found := false
	walk(root, func(n planNode) {
		if n.IndexName != "" && n.IndexName == indexName {
			found = true
		}
	})
	return found
}

// quoteIdent double-quotes an identifier only when needed (keeps common DDL
// readable) and escapes embedded quotes.
func quoteIdent(s string) string {
	if reSafeIdent.MatchString(s) {
		return s
	}
	return `"` + strings.ReplaceAll(s, `"`, `""`) + `"`
}

var reSafeIdent = regexp.MustCompile(`^[a-z_][a-z0-9_]*$`)

// dedupeRecommendations keeps the highest-share recommendation per candidate
// index — the same index often helps several queries; we attribute it to the
// most impactful one and don't repeat the DDL.
func dedupeRecommendations(recs []Recommendation) []Recommendation {
	best := map[string]Recommendation{}
	for _, r := range recs {
		k := r.Candidate.key()
		if cur, ok := best[k]; !ok || r.SharePct > cur.SharePct {
			best[k] = r
		}
	}
	out := make([]Recommendation, 0, len(best))
	for _, r := range best {
		out = append(out, r)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].SharePct != out[j].SharePct {
			return out[i].SharePct > out[j].SharePct
		}
		return out[i].ImprovementPct() > out[j].ImprovementPct()
	})
	return out
}
