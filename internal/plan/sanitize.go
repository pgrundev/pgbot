package plan

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"regexp"
	"strings"
	"unicode"

	"github.com/pgrundev/pgbot/internal/conn"
)

// decodeBounded checks size and nesting while tokenizing, before any tree is
// built from the input. Errors never quote the input: a plan holds SQL.
func decodeBounded(js []byte) (any, error) {
	if len(js) > MaxInputBytes {
		return nil, fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, len(js), MaxInputBytes)
	}
	dec := json.NewDecoder(bytes.NewReader(js))
	depth := 0
	for {
		t, err := dec.Token()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, errors.New("plan is not valid JSON")
		}
		if d, ok := t.(json.Delim); ok {
			if d == '{' || d == '[' {
				depth++
			} else {
				depth--
			}
			if depth > 2*MaxDepth+8 { // a node is an object inside a list
				return nil, fmt.Errorf("%w: more than %d levels", ErrTooLarge, MaxDepth)
			}
		}
	}
	dec = json.NewDecoder(bytes.NewReader(js))
	dec.UseNumber() // a query identifier does not fit a float64
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, errors.New("plan is not valid JSON")
	}
	if dec.Decode(new(any)) != io.EOF {
		return nil, errors.New("plan is not one JSON document")
	}
	return v, nil
}

type parser struct{ nodes, removed int }

func (p *parser) node(m map[string]any, depth int) (*DocNode, error) {
	p.nodes++
	if depth > MaxDepth || p.nodes > MaxNodes {
		return nil, fmt.Errorf("%w: more than %d levels or %d nodes", ErrTooLarge, MaxDepth, MaxNodes)
	}
	used := map[string]bool{"Plans": true, "Async Capable": true, "Inner Unique": true, "Single Copy": true,
		"Full-sort Groups": true, "Pre-sorted Groups": true}
	str := func(k string) string {
		s, ok := m[k].(string)
		used[k] = used[k] || ok
		return s
	}
	name := func(k string) string { return cleanName(str(k)) }
	expr := func(k string) string { return CleanExpr(str(k)) }
	list := func(k string) (out []string) {
		arr, ok := m[k].([]any)
		used[k] = used[k] || ok
		for _, v := range arr {
			if s, ok := v.(string); ok && len(out) < maxListItems {
				out = append(out, CleanExpr(s))
			}
		}
		return out
	}
	f := func(keys ...string) (sum *float64) {
		for _, k := range keys {
			v := num(m, k)
			used[k] = used[k] || v != nil
			sum = plus(sum, v)
		}
		return sum
	}
	flag := func(k string) bool {
		b, ok := m[k].(bool)
		used[k] = used[k] || ok
		return b
	}

	n := &DocNode{
		Type: name("Node Type"), Operation: name("Operation"), Strategy: name("Strategy"), PartialMode: name("Partial Mode"),
		Parent: name("Parent Relationship"), JoinType: name("Join Type"),
		Schema: name("Schema"), Relation: name("Relation Name"), Alias: name("Alias"), Index: name("Index Name"),
		ScanDirection: name("Scan Direction"), CTE: name("CTE Name"), Subplan: name("Subplan Name"), Function: name("Function Name"),
		ParallelAware: flag("Parallel Aware"), Disabled: flag("Disabled"),
		Filter: expr("Filter"), IndexCond: expr("Index Cond"), RecheckCond: expr("Recheck Cond"), HashCond: expr("Hash Cond"),
		MergeCond: expr("Merge Cond"), JoinFilter: expr("Join Filter"),
		SortKey: list("Sort Key"), PresortedKey: list("Presorted Key"), GroupKey: list("Group Key"),
		StartupCost: f("Startup Cost"), TotalCost: f("Total Cost"), PlanRows: f("Plan Rows"), PlanWidth: f("Plan Width"),
		WorkersPlanned: f("Workers Planned"), WorkersLaunched: f("Workers Launched"),
		ActualRows: f("Actual Rows"), ActualLoops: f("Actual Loops"),
		ActualStartupMS: f("Actual Startup Time"), ActualTotalMS: f("Actual Total Time"),
		RowsRemovedFilter: f("Rows Removed by Filter"), RowsRemovedJoin: f("Rows Removed by Join Filter"),
		RowsRemovedCheck: f("Rows Removed by Index Recheck"), HeapFetches: f("Heap Fetches"), IndexSearches: f("Index Searches"),
		SharedHit: f("Shared Hit Blocks"), SharedRead: f("Shared Read Blocks"), SharedDirty: f("Shared Dirtied Blocks"),
		TempRead: f("Temp Read Blocks"), TempWritten: f("Temp Written Blocks"),
		// PostgreSQL 17 split the one timing into shared, local and temp.
		IOReadMS:   f("I/O Read Time", "Shared I/O Read Time", "Local I/O Read Time", "Temp I/O Read Time"),
		SortMethod: name("Sort Method"), SpaceType: name("Sort Space Type"), SpaceUsedKB: f("Sort Space Used"),
		HashBatches: f("Hash Batches", "HashAgg Batches"), DiskUsageKB: f("Disk Usage"), PeakMemKB: f("Peak Memory Usage"),
	}
	if n.Type == "" {
		return nil, errors.New("plan node without a Node Type")
	}
	for _, k := range []string{"Order By", "TID Cond", "One-Time Filter", "Run Condition", "Cache Key"} {
		if e := expr(k); e != "" && n.OtherCond == "" {
			n.OtherCond = strings.ToLower(k) + ": " + e
		}
	}
	incrementalSort(m, n)
	for k := range m {
		if !used[k] { // "Output", "Function Call", "Remote SQL", "Workers", unknown fields
			p.removed++
		}
	}

	kids, _ := m["Plans"].([]any)
	for _, k := range kids {
		km, ok := k.(map[string]any)
		if !ok {
			return nil, errors.New("plan node list holds something that is not a node")
		}
		c, err := p.node(km, depth+1)
		if err != nil {
			return nil, err
		}
		n.Children = append(n.Children, c)
	}
	return n, nil
}

// incrementalSort folds the per-group sort blocks into the ordinary fields: the
// peak used, and Disk when any group spilled.
func incrementalSort(m map[string]any, n *DocNode) {
	for _, g := range []string{"Full-sort Groups", "Pre-sorted Groups"} {
		gm, _ := m[g].(map[string]any)
		for _, typ := range []string{"Memory", "Disk"} {
			sm, _ := gm["Sort Space "+typ].(map[string]any)
			peak := num(sm, "Peak Sort Space Used")
			switch {
			case peak == nil:
			case n.SpaceUsedKB == nil, typ == "Disk" && n.SpaceType != "Disk", typ == n.SpaceType && *peak > *n.SpaceUsedKB:
				n.SpaceType, n.SpaceUsedKB = typ, peak
			}
		}
	}
}

// clean re-sanitizes a decoded node in place.
func (n *DocNode) clean(depth int, count *int) error {
	*count++
	if depth > MaxDepth || *count > MaxNodes {
		return fmt.Errorf("%w: more than %d levels or %d nodes", ErrTooLarge, MaxDepth, MaxNodes)
	}
	if n == nil || n.Type == "" {
		return errors.New("plan document has a node without a type")
	}
	for _, s := range []*string{&n.Type, &n.Operation, &n.Strategy, &n.PartialMode, &n.Parent, &n.JoinType, &n.Schema, &n.Relation,
		&n.Alias, &n.Index, &n.ScanDirection, &n.CTE, &n.Subplan, &n.Function, &n.SortMethod, &n.SpaceType} {
		*s = cleanName(*s)
	}
	for _, s := range []*string{&n.Filter, &n.IndexCond, &n.RecheckCond, &n.HashCond, &n.MergeCond, &n.JoinFilter, &n.OtherCond} {
		*s = CleanExpr(*s)
	}
	for _, l := range []*[]string{&n.SortKey, &n.PresortedKey, &n.GroupKey} {
		*l = (*l)[:min(len(*l), maxListItems)]
		for i := range *l {
			(*l)[i] = CleanExpr((*l)[i])
		}
	}
	for _, c := range n.Children {
		if err := c.clean(depth+1, count); err != nil {
			return err
		}
	}
	return nil
}

var (
	reQueryID = regexp.MustCompile(`^-?\d{1,20}$`)
	reSetting = regexp.MustCompile(`^[A-Za-z0-9_.+-]{1,32}$`)
)

// The marks ScrubQueryText leaves. On one line `-- ?` would comment out what
// follows, and two $REDACTED$ would read as one quoted region.
var plainMarks = strings.NewReplacer("-- ?", " ", "/* ? */", " ", "$REDACTED$", "'?'")

// CleanExpr removes every constant and comment from a SQL expression or
// statement and bounds its length. Column names, operators and $N placeholders
// stay. Cleaning the result again changes nothing: a stored document is cleaned
// on every read, and its id covers this text.
func CleanExpr(s string) string {
	for range 8 { // SQL is stable after one round; malformed text may need more
		next := cleanOnce(s)
		if next == s {
			return s
		}
		s = next
	}
	return "?"
}

// cleanStatement is CleanExpr for a whole statement, which can also name roles.
func cleanStatement(s string) string { return CleanExpr(conn.ScrubStatement(CleanExpr(s))) }

func cleanOnce(s string) string {
	if s == "" {
		return ""
	}
	parts := strings.Split(conn.ScrubQueryText(s), `"`)
	for i := 0; i < len(parts); i += 2 { // odd parts are quoted identifiers
		parts[i] = plainMarks.Replace(parts[i])
	}
	s = strings.TrimSpace(printable(strings.Join(parts, `"`)))
	if len(s) <= maxExprBytes {
		return s
	}
	// Cut between words, so half a marker is never left behind.
	s = s[:maxExprBytes-len("…")]
	if i := strings.LastIndexByte(s, ' '); i > 0 {
		s = s[:i]
	}
	return strings.ToValidUTF8(s, "") + "…"
}

// cleanName bounds an identifier and drops control characters, so an object
// name cannot move a terminal cursor.
func cleanName(s string) string { return clip(printable(s), maxNameBytes) }

func printable(s string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
			return ' '
		case unicode.IsControl(r) || unicode.Is(unicode.Cf, r):
			return -1
		}
		return r
	}, s)
}

// clip cuts at a rune boundary. Constants are gone by then, so a cut cannot
// expose half of one.
func clip(s string, limit int) string {
	if len(s) <= limit {
		return s
	}
	return strings.ToValidUTF8(s[:limit-len("…")], "") + "…"
}

// planSettings are the only settings a document keeps: planner knobs with
// numeric or keyword values. search_path and the like name private objects.
var planSettings = map[string]bool{
	"work_mem": true, "hash_mem_multiplier": true, "shared_buffers": true, "effective_cache_size": true, "effective_io_concurrency": true,
	"random_page_cost": true, "seq_page_cost": true, "cpu_tuple_cost": true, "cpu_index_tuple_cost": true, "cpu_operator_cost": true,
	"parallel_setup_cost": true, "parallel_tuple_cost": true, "max_parallel_workers": true, "max_parallel_workers_per_gather": true,
	"min_parallel_table_scan_size": true, "min_parallel_index_scan_size": true, "from_collapse_limit": true, "join_collapse_limit": true,
	"plan_cache_mode": true, "constraint_exclusion": true, "cursor_tuple_fraction": true, "jit": true, "jit_above_cost": true,
	"geqo": true, "geqo_threshold": true, "temp_buffers": true, "debug_parallel_query": true, "recursive_worktable_factor": true,
}

func cleanSettings(in map[string]any, removed *int) map[string]string {
	var out map[string]string
	for k, v := range in {
		s, _ := v.(string)
		known := planSettings[k] || strings.HasPrefix(k, "enable_") && reSetting.MatchString(k)
		if !known || !reSetting.MatchString(s) {
			*removed++
			continue
		}
		if out == nil {
			out = map[string]string{}
		}
		out[k] = s
	}
	return out
}

func num(m map[string]any, k string) *float64 {
	n, ok := m[k].(json.Number)
	if !ok {
		return nil
	}
	v, err := n.Float64()
	if err != nil || math.IsInf(v, 0) {
		return nil
	}
	return &v
}

func plus(a, b *float64) *float64 {
	switch {
	case a == nil:
		return b
	case b == nil:
		return a
	}
	sum := *a + *b
	return &sum
}

func queryIdentifier(v any) string {
	if s := fmt.Sprint(v); v != nil && s != "0" && reQueryID.MatchString(s) {
		return s
	}
	return ""
}
