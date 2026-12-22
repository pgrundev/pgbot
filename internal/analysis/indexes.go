package analysis

import (
	"cmp"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/pgrundev/pgbot/internal/advice"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

// Thresholds of the index advisor.
const (
	minIndexTableRows  = 10_000 // PostgreSQL rightly scans smaller tables
	minIndexTablePages = 500    // 4 MB
	minCandidateCalls  = 20     // a one-off query does not earn a permanent index
	minCandidateShare  = 0.01   // of all execution time
	fullScanShare      = 0.5    // blocks touched per call ÷ table pages
	maxSelectivity     = 0.05   // rows returned per call ÷ table rows
	minUnusedBytes     = 1 << 20
	minUnusedDays      = 7.0
	lowUseMinBytes     = 64 << 20
	lowUseMinWrites    = 100_000
	maxIndexKeys       = 3
)

const concurrentlyNote = "CONCURRENTLY cannot run inside a transaction block; it blocks neither reads nor writes but waits for older transactions"

// Indexes reviews the workload for missing indexes and the catalogue for ones
// that cost more than they give.
func Indexes(ev Evidence) (out []advice.Advice, notes []string) {
	c := ev.Snapshot
	add := func(a advice.Advice) {
		a.Advisor = advice.AdvisorIndex
		if a.Basis == "" {
			a.Basis = advice.BasisWorkload
		}
		if a.Window == nil {
			a.Window = statsWindow(c)
		}
		out = append(out, finish(a))
	}
	covered := map[string]bool{} // object of a planner-validated proposal
	for _, a := range ev.Validated {
		covered[sameIndex(a.Object)] = true
		add(a)
	}
	missing, skipped := missingIndexes(ev)
	for _, a := range missing {
		if !covered[sameIndex(a.Object)] {
			covered[sameIndex(a.Object)] = true
			add(a)
		}
	}
	notes = append(notes, skipped...)
	for _, a := range foreignKeys(c) {
		if !servesForeignKey(out, a, ev.Dismissed) && !covered[sameIndex(a.Object)] {
			add(a)
		}
	}
	if c.Indexes == nil || len(c.Indexes.Catalog) == 0 {
		if c.Indexes != nil && c.Indexes.Total > 0 {
			notes = append(notes, "index: this snapshot has no index catalogue, so duplicate and unused indexes were not reviewed")
		}
		return out, notes
	}
	if c.Indexes.CatalogTruncated {
		notes = append(notes, fmt.Sprintf("index: only the %d largest indexes were reviewed", len(c.Indexes.Catalog)))
	}
	dropped := map[string]bool{}
	for _, a := range overlapping(c, dropped) {
		add(a)
	}
	quiet := ""
	for _, ix := range c.Indexes.Catalog {
		if dropped[ix.Schema+"."+ix.Name] {
			continue
		}
		if !ix.Valid {
			add(invalidIndex(c, ix))
			continue
		}
		a, ok, why := littleUsed(c, ix)
		if ok {
			add(a)
		}
		quiet = cmp.Or(quiet, why)
	}
	if quiet != "" {
		notes = append(notes, quiet)
	}
	return out, notes
}

func indexObject(schema, table string, keys []string) string {
	return schema + "." + table + "(" + strings.Join(keys, ",") + ")"
}

// proposal is a missing index derived from statistics and query text alone.
type proposal struct {
	table   model.TableStat
	keys    []string // quoted, with DESC where the query sorts that way
	columns []string
	queries []model.QueryStat
	joined  bool // seen in a join
}

func missingIndexes(ev Evidence) (out []advice.Advice, notes []string) {
	c := ev.Snapshot
	if c.Queries == nil || !c.Queries.Enabled || c.Tables == nil || c.Indexes == nil {
		return nil, nil
	}
	proposals, order := map[string]*proposal{}, []string{}
	oneOff := 0
	for _, q := range mergeByID(c.Queries.Top) {
		if ev.Planned[q.QueryID] {
			continue // the planner has already said yes or no
		}
		if c.Queries.TotalExecMS > 0 && q.TotalMS < minCandidateShare*c.Queries.TotalExecMS {
			continue
		}
		sh := readShape(q.Query)
		for i := range sh.tables {
			st := &sh.tables[i]
			t, ok := findTable(c, st.schema, st.name)
			if !ok || !scansWhole(q, t, st, len(sh.tables)) {
				continue
			}
			keys, cols := candidateKeys(st)
			if len(keys) == 0 || servedAlready(c.Indexes.Catalog, t, cols) {
				continue
			}
			if q.Calls < minCandidateCalls {
				oneOff++
				continue
			}
			id := indexObject(t.Schema, t.Name, keys)
			p := proposals[id]
			if p == nil {
				p = &proposal{table: t, keys: keys, columns: cols}
				proposals[id] = p
				order = append(order, id)
			}
			p.queries, p.joined = append(p.queries, q), p.joined || len(sh.tables) > 1
		}
	}
	if oneOff > 0 {
		notes = append(notes, fmt.Sprintf("index: %d query shape(s) read a whole table but ran fewer than %d times; an index would cost more than it saves", oneOff, minCandidateCalls))
	}
	order = foldPrefixes(proposals, order)
	for _, id := range order {
		a := missingAdvice(c, proposals[id])
		for _, u := range ev.Unplanned {
			if strconv.FormatInt(u.QueryID, 10) == a.QueryID {
				a.Limitations = append([]string{"the planner could not check this query: " + u.Why()}, a.Limitations...)
			}
		}
		out = append(out, a)
	}
	return out, notes
}

// unreadable counts the busy statements that read a lot but are written in a way
// readShape does not follow (CTEs, subqueries, ...). Silence about them is a gap,
// not a clean bill.
func unreadable(c *model.Context) (n int, share float64) {
	if c.Queries == nil || !c.Queries.Enabled || c.Queries.TotalExecMS <= 0 {
		return 0, 0
	}
	for _, q := range mergeByID(c.Queries.Top) {
		if q.TotalMS < minCandidateShare*c.Queries.TotalExecMS || q.Calls <= 0 || q.SharedHit == nil || q.SharedRead == nil ||
			(*q.SharedHit+*q.SharedRead)/q.Calls < minIndexTablePages || len(readShape(q.Query).tables) > 0 {
			continue
		}
		ts, ok := tokenize(q.Query)
		if !ok || slices.ContainsFunc(ts, func(t token) bool { return t.is("where", "join") }) {
			n++
			share += q.TotalMS / c.Queries.TotalExecMS
		}
	}
	return n, share
}

// foldPrefixes merges a proposal into a wider one that starts with its keys, so
// one index serves both queries.
func foldPrefixes(ps map[string]*proposal, order []string) []string {
	return slices.DeleteFunc(order, func(id string) bool {
		p := ps[id]
		for _, other := range order {
			w := ps[other]
			if w == p || w.table.Schema != p.table.Schema || w.table.Name != p.table.Name || len(w.keys) <= len(p.keys) {
				continue
			}
			if slices.Equal(w.keys[:len(p.keys)], p.keys) {
				w.queries, w.joined = append(w.queries, p.queries...), w.joined || p.joined
				return true
			}
		}
		return false
	})
}

func mergeByID(top []model.QueryStat) []model.QueryStat {
	at, out := map[int64]int{}, []model.QueryStat{}
	for _, q := range top {
		if i, ok := at[q.QueryID]; ok {
			m := addStat(out[i], q)
			m.MeanMS = m.TotalMS / float64(max(m.Calls, 1))
			out[i] = m
			continue
		}
		at[q.QueryID] = len(out)
		out = append(out, q)
	}
	return out
}

// findTable resolves a name from query text. An unqualified name that exists in
// two schemas is ambiguous and stays unresolved.
func findTable(c *model.Context, schema, name string) (model.TableStat, bool) {
	var hit *model.TableStat
	tables := allTables(c)
	for i := range tables {
		if t := &tables[i]; t.Name == name && (schema == "" || t.Schema == schema) {
			if hit != nil {
				return model.TableStat{}, false
			}
			hit = t
		}
	}
	if hit == nil {
		return model.TableStat{}, false
	}
	return *hit, true
}

// scansWhole is the evidence a statistics-only proposal stands on: on average
// each call touches at least half the table's pages and returns a sliver of it.
// A sequential-scan counter alone proves neither, and is never used.
func scansWhole(q model.QueryStat, t model.TableStat, st *shapeTable, tables int) bool {
	if t.LiveTuples < minIndexTableRows || t.RelPages == nil || *t.RelPages < minIndexTablePages || q.SharedHit == nil || q.SharedRead == nil || q.Calls <= 0 {
		return false
	}
	touched := float64(*q.SharedHit+*q.SharedRead) / float64(q.Calls)
	if touched < fullScanShare*float64(*t.RelPages) {
		return false
	}
	rows := float64(q.Rows) / float64(q.Calls)
	return tables > 1 || rows <= maxSelectivity*float64(t.LiveTuples)
}

// candidateKeys orders columns the way a btree uses them: equality first, then
// either the sort order or one range column.
func candidateKeys(t *shapeTable) (keys, cols []string) {
	add := func(col, dir string) {
		if len(keys) < maxIndexKeys && !slices.Contains(cols, col) {
			keys, cols = append(keys, conn.QuoteIdent(col)+dir), append(cols, col)
		}
	}
	for _, col := range t.eq {
		add(col, "")
	}
	if len(t.eq) == 0 {
		for _, col := range t.join {
			add(col, "")
		}
	}
	// A sort is only worth indexing when a LIMIT lets the scan stop early.
	if len(t.order) > 0 && t.limited && (len(t.rng) == 0 || t.rng[0] == t.order[0].column) {
		mixed := false
		for _, k := range t.order {
			mixed = mixed || k.desc != t.order[0].desc
		}
		for _, k := range t.order {
			dir := "" // a btree reads backwards, so direction matters only when mixed
			if mixed && k.desc {
				dir = " DESC"
			}
			add(k.column, dir)
		}
	} else if len(t.rng) > 0 && len(keys) > 0 {
		add(t.rng[0], "")
	}
	return keys, cols
}

// servedAlready: a usable index already starts with the first column, so the
// question is why it is not used — a plan answers that, not another index.
func servedAlready(catalog []model.IndexDetail, t model.TableStat, cols []string) bool {
	for _, ix := range catalog {
		if ix.Schema == t.Schema && ix.Table == t.Name && ix.Valid && ix.Predicate == "" && len(ix.Keys) > 0 &&
			ix.Keys[0] == conn.QuoteIdent(cols[0]) {
			return true
		}
	}
	return false
}

func missingAdvice(c *model.Context, p *proposal) advice.Advice {
	t := p.table
	var calls, total, blocks, rows float64
	for _, q := range p.queries {
		calls, total, rows = calls+float64(q.Calls), total+q.TotalMS, rows+float64(q.Rows)
		blocks += float64(*q.SharedHit + *q.SharedRead)
	}
	a := advice.Advice{
		Rule: "index.missing", Severity: model.SeverityInfo, Object: indexObject(t.Schema, t.Name, p.keys),
		Title: fmt.Sprintf("Candidate index on %s.%s (%s)", t.Schema, t.Name, strings.Join(p.keys, ", ")),
		Evidence: []advice.Evidence{
			num("calls", calls, "calls", model.ExactnessCumulative),
			num("execution time", total/1000, "s", model.ExactnessCumulative),
			num("blocks touched per call", blocks/calls, "blocks", model.ExactnessCumulative),
			num("table size", float64(*t.RelPages), "blocks", exactEstimated),
			num("rows returned per call", rows/calls, "rows", model.ExactnessCumulative),
			num("table rows", float64(t.LiveTuples), "rows", exactEstimated),
		},
		Confidence:  0.5,
		Assumptions: []string{"the columns were read from normalized query text; parameter values and their selectivity are not visible"},
		Limitations: []string{"not checked by the planner: install hypopg on a copy and run pgbot advise there, or test on a branch"},
		Verify:      advice.Verify{Eligible: true, Kind: "create_index"},
	}
	if c.Queries.TotalExecMS > 0 {
		share := total / c.Queries.TotalExecMS
		a.Evidence = append(a.Evidence, num("share of all execution time", share, "ratio", model.ExactnessCumulative))
		if share >= 0.1 {
			a.Severity = model.SeverityWarn
		}
	}
	if p.joined {
		a.Limitations = append(a.Limitations, "the blocks were counted for all tables of the join, so another one may be the one that is read whole")
	}
	if len(p.queries) == 1 {
		a.QueryID = strconv.FormatInt(p.queries[0].QueryID, 10)
	}
	for _, q := range p.queries[:min(len(p.queries), 3)] {
		a.Evidence = append(a.Evidence, text("query "+strconv.FormatInt(q.QueryID, 10), clipText(conn.ScrubQueryText(q.Query), 300)))
	}
	createIndex(c, &a, t, p.keys)
	return a
}

// createIndex fills the migration, its cost and its way back.
func createIndex(c *model.Context, a *advice.Advice, t model.TableStat, keys []string) {
	name := indexName(t.Name, keys)
	on := fmt.Sprintf("%s ON %s (%s);", conn.QuoteIdent(name), quoted(t.Schema, t.Name), strings.Join(keys, ", "))
	a.SQL = "CREATE INDEX CONCURRENTLY " + on
	a.Rollback = fmt.Sprintf("DROP INDEX CONCURRENTLY IF EXISTS %s;", quoted(t.Schema, name))
	a.Action = "Test it on a copy, then build it off-peak. " + concurrentlyNote + "."
	a.Risks = append(a.Risks,
		fmt.Sprintf("the build reads the whole table (%s) twice and needs disk space for the index", bytesText(t.TotalBytes)),
		"a failed or cancelled concurrent build leaves an INVALID index: drop it before trying again",
		writeCost(c, t))
	if t.Updates > 0 && float64(t.HotUpdates) > 0.5*float64(t.Updates) {
		a.Risks = append(a.Risks, "many updates here are HOT (they touch no index); if they change an indexed column, they no longer will be")
	}
	if isPartitioned(c, t) {
		a.Limitations = append(a.Limitations, "this is a partitioned table: CONCURRENTLY works per partition only, so build on each partition and attach")
	}
}

func isPartitioned(c *model.Context, t model.TableStat) bool {
	return c.Tables != nil && slices.ContainsFunc(c.Tables.Partitioned, func(p model.PartitionRollup) bool {
		return p.Schema == t.Schema && p.Name == t.Name
	})
}

// writeCost says what the index adds to every write, with the measured rate
// when the counters allow one.
func writeCost(c *model.Context, t model.TableStat) string {
	existing := 0
	if c.Indexes != nil {
		for _, ix := range c.Indexes.Catalog {
			if ix.Schema == t.Schema && ix.Table == t.Name {
				existing++
			}
		}
	}
	s := fmt.Sprintf("every insert and every non-HOT update must also maintain it, beside the %d index(es) already there", existing)
	if w := writes(t); w > 0 {
		if days := statsDays(c); days >= 1 {
			s += fmt.Sprintf(" (about %s row writes a day)", count(w/days))
		} else {
			s += fmt.Sprintf(" (%s row writes counted so far)", count(w))
		}
	}
	return s
}

func writes(t model.TableStat) float64 {
	n := churn(t)
	if t.Inserts != nil {
		n += float64(*t.Inserts)
	}
	return n
}

func indexName(table string, keys []string) string {
	s := table
	for _, k := range keys {
		s += "_" + strings.Trim(strings.TrimSuffix(k, " DESC"), `"`)
	}
	s = strings.ReplaceAll(s, `""`, `"`) + "_idx"
	for len(s) > 63 { // NAMEDATALEN - 1, cut on a rune boundary
		r := []rune(strings.TrimSuffix(s, "_idx"))
		s = string(r[:len(r)-1]) + "_idx"
	}
	return s
}

func foreignKeys(c *model.Context) (out []advice.Advice) {
	if c.Indexes == nil {
		return nil
	}
	for _, fk := range c.Indexes.UnindexedFKs {
		t, ok := findTable(c, fk.Schema, fk.Table)
		if !ok || t.LiveTuples < minIndexTableRows {
			continue
		}
		var keys []string
		for _, col := range strings.Split(fk.Columns, ",") {
			keys = append(keys, conn.QuoteIdent(strings.Trim(strings.TrimSpace(col), `"`)))
		}
		a := advice.Advice{
			Rule: "index.foreign_key", Severity: model.SeverityInfo, Object: indexObject(fk.Schema, fk.Table, keys), Confidence: 0.5,
			Title: fmt.Sprintf("Foreign key %s on %s.%s has no index", fk.Constraint, fk.Schema, fk.Table),
			Evidence: []advice.Evidence{
				text("constraint", fk.Constraint),
				num("child table rows", float64(t.LiveTuples), "rows", exactEstimated),
				num("child table size", float64(fk.ChildBytes), "bytes", model.ExactnessScraped),
			},
			Limitations: []string{"it only pays off if parent rows are deleted or their keys updated, or if you join on it; neither is measured here"},
			Verify:      advice.Verify{Eligible: true, Kind: "create_index", Reason: "a branch must include deletes on the parent to show the gain"},
		}
		createIndex(c, &a, t, keys)
		out = append(out, a)
	}
	return out
}

// servesForeignKey looks for a proposed index that starts with the constraint's
// columns, in any order: it does the foreign key's job too, so one index is
// proposed and the constraint is named as a further benefit.
func servesForeignKey(proposed []advice.Advice, fk advice.Advice, dismissed map[string]bool) bool {
	table, want, _ := splitObject(fk.Object)
	for i := range proposed {
		p := &proposed[i]
		t, keys, ok := splitObject(p.Object)
		if !ok || p.Rule != "index.missing" || t != table || dismissed[p.ID] || len(keys) < len(want) {
			continue
		}
		if !slices.ContainsFunc(keys[:len(want)], func(k string) bool { return !slices.Contains(want, k) }) {
			p.Evidence = append(p.Evidence, text("also serves", "foreign key "+fk.Evidence[0].Text+", which has no index of its own"))
			return true
		}
	}
	return false
}

// sameIndex is an index object without sort directions. The planner path writes
// "created_at DESC" where the statistics path writes "created_at"; both mean one
// recommendation, with one ID and one dismissal.
func sameIndex(object string) string {
	table, keys, ok := splitObject(object)
	if !ok {
		return object
	}
	return table + "(" + strings.Join(keys, ",") + ")"
}

// splitObject undoes indexObject; sort directions are dropped.
func splitObject(o string) (table string, keys []string, ok bool) {
	table, rest, ok := strings.Cut(strings.TrimSuffix(o, ")"), "(")
	for _, k := range strings.Split(rest, ",") {
		k, _, _ = strings.Cut(k, " DESC")
		k, _, _ = strings.Cut(k, " ASC")
		keys = append(keys, k)
	}
	return table, keys, ok
}

// protected explains why an index must stay, whatever its scan count.
func protected(ix model.IndexDetail) string {
	switch {
	case ix.Primary:
		return "it is the primary key"
	case ix.Constraint != "":
		return "constraint " + ix.Constraint + " depends on it"
	case ix.Unique:
		return "it enforces uniqueness"
	case ix.ReplicaIdentity:
		return "logical replication identifies rows by it"
	}
	return ""
}

func at(list []string, i int) string {
	if i < len(list) {
		return list[i]
	}
	return ""
}

// mirrored is the order a backward scan reads: a single key serves both.
var mirrored = map[string]string{"": "DESC", "DESC": "", "NULLS FIRST": "DESC NULLS LAST", "DESC NULLS LAST": "NULLS FIRST"}

// covers reports whether b can answer everything a can: same access method and
// predicate, a's keys leading b's with equal order, class and collation, and a's
// payload inside b.
func covers(b, a model.IndexDetail) bool {
	if !b.Valid || a.Method != b.Method || a.Predicate != b.Predicate || a.Schema != b.Schema || a.Table != b.Table ||
		len(a.Keys) == 0 || len(a.Keys) > len(b.Keys) || len(b.Keys) > len(a.Keys) && a.Method != "btree" {
		return false
	}
	for i := range a.Keys {
		if a.Keys[i] != b.Keys[i] || at(a.Opclasses, i) != at(b.Opclasses, i) || at(a.Collations, i) != at(b.Collations, i) {
			return false
		}
		if x, y := at(a.Options, i), at(b.Options, i); x != y && (len(a.Keys) > 1 || mirrored[x] != y) {
			return false
		}
	}
	for _, col := range a.Include {
		if !slices.Contains(b.Keys, col) && !slices.Contains(b.Include, col) {
			return false
		}
	}
	return true
}

func overlapping(c *model.Context, dropped map[string]bool) (out []advice.Advice) {
	cat := c.Indexes.Catalog
	for i, a := range cat {
		if !a.Valid || protected(a) != "" {
			continue
		}
		for j, b := range cat {
			if i == j || dropped[b.Schema+"."+b.Name] || !covers(b, a) {
				continue
			}
			same := covers(a, b)
			// Of two droppable twins, drop the less used; ties go to the later name.
			if same && protected(b) == "" && (a.Scans > b.Scans || a.Scans == b.Scans && a.Name < b.Name) {
				continue
			}
			dropped[a.Schema+"."+a.Name] = true
			out = append(out, overlapAdvice(c, a, b, same))
			break
		}
	}
	return out
}

func overlapAdvice(c *model.Context, a, b model.IndexDetail, same bool) advice.Advice {
	rule, title := "index.overlapping", fmt.Sprintf("%s is covered by %s", a.Name, b.Name)
	conf := 0.65
	if same {
		rule, title, conf = "index.duplicate", fmt.Sprintf("%s duplicates %s", a.Name, b.Name), 0.8
	}
	ad := advice.Advice{
		Rule: rule, Severity: model.SeverityInfo, Object: a.Schema + "." + a.Name, Title: title, Confidence: conf,
		Evidence: []advice.Evidence{
			text("this index", a.Definition), text("the other index", b.Definition),
			num("size", float64(a.Bytes), "bytes", model.ExactnessScraped),
			num("scans of this index", float64(a.Scans), "scans", model.ExactnessCumulative),
			num("scans of the other", float64(b.Scans), "scans", model.ExactnessCumulative),
		},
	}
	if !same {
		ad.Limitations = append(ad.Limitations, fmt.Sprintf("the other index is wider (%s), so some scans will read a little more", bytesText(b.Bytes)))
	}
	dropIndex(c, &ad, a)
	return ad
}

// reMasked finds the numbered placeholders internal/mask puts in place of
// constants. PostgreSQL never prints a parameter in an index definition.
var reMasked = regexp.MustCompile(`\$\d`)

// dropIndex fills the statement, its cautions and the exact way back.
func dropIndex(c *model.Context, a *advice.Advice, ix model.IndexDetail) {
	a.SQL = fmt.Sprintf("DROP INDEX CONCURRENTLY %s;", quoted(ix.Schema, ix.Name))
	a.Rollback = strings.Replace(ix.Definition, "INDEX ", "INDEX CONCURRENTLY ", 1) + ";"
	a.Action = "Confirm nothing outside these statistics needs it (standbys, monthly jobs, query hints by name), then drop it. " + concurrentlyNote + "."
	if only := "INDEX " + conn.QuoteIdent(ix.Name) + " ON ONLY "; strings.Contains(ix.Definition, only) { // the index of a partitioned table
		a.SQL = strings.Replace(a.SQL, "CONCURRENTLY ", "", 1)
		a.Rollback = strings.Replace(ix.Definition, " ON ONLY ", " ON ", 1) + ";"
		a.Action = "Confirm nothing outside these statistics needs it, then drop it in a quiet moment."
		a.Risks = append(a.Risks, "a partitioned index cannot be dropped CONCURRENTLY: the statement blocks reads and writes of the table and its partitions until it commits")
		a.Limitations = append(a.Limitations, "size and scans are counted on the partitions, not here")
	}
	if reMasked.MatchString(ix.Definition) {
		a.Rollback = "-- Before dropping it, save what this prints. It is the statement that builds the index again:\n" +
			"SELECT pg_get_indexdef(" + "'" + strings.ReplaceAll(quoted(ix.Schema, ix.Name), "'", "''") + "'::regclass);"
		a.Limitations = append(a.Limitations, "the constants in its definition are not in this report; $1, $2, ... stand for them")
	}
	a.Risks = append(a.Risks, "queries that chose it will be planned again, and rebuilding a large index takes time")
	a.Verify = advice.Verify{Eligible: true, Kind: "drop_index", Reason: "a branch shows the affected queries still plan well, not that no other query needs it"}
	if r := c.Replication; r != nil && (len(r.Replicas) > 0 || r.IsReplica) {
		a.Limitations = append(a.Limitations, "scan counts are per server: check the same index on every standby before dropping it")
	}
	if t, ok := findTable(c, ix.Schema, ix.Table); ok && writes(t) > 0 {
		a.Evidence = append(a.Evidence, num("row writes to the table", writes(t), "rows", model.ExactnessCumulative))
	}
}

func invalidIndex(c *model.Context, ix model.IndexDetail) advice.Advice {
	a := advice.Advice{
		Rule: "index.invalid", Severity: model.SeverityWarn, Object: ix.Schema + "." + ix.Name, Confidence: 0.8,
		Title: fmt.Sprintf("%s is invalid: no query can use it", ix.Name),
		Evidence: []advice.Evidence{text("definition", ix.Definition),
			num("size", float64(ix.Bytes), "bytes", model.ExactnessScraped)},
		Limitations: []string{"a concurrent build still in progress looks the same"},
	}
	dropIndex(c, &a, ix)
	a.Risks = nil
	a.Action = "Check that no CREATE INDEX or REINDEX CONCURRENTLY is still running, then drop it and build it again if it is still wanted."
	a.Verify = advice.Verify{Reason: "the state exists only on this server"}
	if c.Progress != nil {
		for _, op := range c.Progress.Operations {
			if op.Operation == "create_index" && (op.Relation == ix.Table || op.Relation == ix.Schema+"."+ix.Table) {
				a.Severity, a.SQL, a.Rollback, a.Confidence = model.SeverityInfo, "", "", 0.3
				a.Evidence = append(a.Evidence, text("index build in progress on this table", progressText(op)))
				a.Action = "An index build is running on this table. Wait for it to finish before judging this index."
			}
		}
	}
	return a
}

// littleUsed judges scan counts, which mean nothing until enough time has been
// counted. why explains a refusal.
func littleUsed(c *model.Context, ix model.IndexDetail) (a advice.Advice, ok bool, why string) {
	if protected(ix) != "" || ix.Bytes < minUnusedBytes {
		return a, false, ""
	}
	days := statsDays(c)
	t, _ := findTable(c, ix.Schema, ix.Table)
	low := ix.Scans > 0 && ix.Bytes >= lowUseMinBytes && writes(t) >= lowUseMinWrites && float64(ix.Scans) < days
	if ix.Scans > 0 && !low {
		return a, false, ""
	}
	if days < minUnusedDays {
		return a, false, fmt.Sprintf("index: scan counts cover %s since the last statistics reset; unused indexes are judged after %.0f days", spanText(days), minUnusedDays)
	}
	a = advice.Advice{
		Rule: "index.unused", Severity: model.SeverityInfo, Object: ix.Schema + "." + ix.Name, Confidence: 0.55,
		Title: fmt.Sprintf("%s has no recorded scan; statistics cover %.0f days", ix.Name, days),
		Evidence: []advice.Evidence{
			num("scans", float64(ix.Scans), "scans", model.ExactnessCumulative),
			num("days counted", days, "days", model.ExactnessScraped),
			num("size", float64(ix.Bytes), "bytes", model.ExactnessScraped),
			text("definition", ix.Definition),
		},
		Limitations: []string{"a job that runs less often than the counted period would not show",
			"PostgreSQL does not record when an index was built: a new one has had less time to be used"},
	}
	if low {
		a.Rule, a.Confidence = "index.low_use", 0.4
		a.Title = fmt.Sprintf("%s is scanned less than once a day on a heavily written table", ix.Name)
	}
	if ix.LastScan != nil {
		a.Evidence = append(a.Evidence, text("last scan", ix.LastScan.UTC().Format("2006-01-02 15:04 MST")))
	}
	if ix.Predicate != "" {
		a.Limitations = append(a.Limitations, "it is a partial index, which often serves one rare but important query")
	}
	if ix.Method != "btree" {
		a.Limitations = append(a.Limitations, "it is a "+ix.Method+" index; no btree can answer the searches it was built for")
	}
	dropIndex(c, &a, ix)
	return a, true, ""
}

func clipText(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + " ..."
	}
	return s
}

func spanText(days float64) string {
	if days < 1 {
		return "less than a day"
	}
	return fmt.Sprintf("only %.1f days", days)
}
