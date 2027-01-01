package analysis

import "strings"

// shape is what an index could serve in one normalized statement. It is read
// from pg_stat_statements text, where values are already $n, by a deliberately
// small reader: anything it does not fully understand makes it give up, because
// a wrong index is worse than no advice.
type shape struct {
	tables []shapeTable
	reason string // why nothing was derived
}

type shapeTable struct {
	schema, name, alias string
	eq, join, rng       []string
	order               []shapeKey // only when every sort key is this table's
	limited             bool
}

type shapeKey struct {
	column string
	desc   bool
}

type token struct {
	s     string // identifiers folded like PostgreSQL does; keywords lower case
	quote bool   // a quoted identifier: never a keyword
	depth int
}

func (t token) is(words ...string) bool {
	if t.quote {
		return false
	}
	for _, w := range words {
		if t.s == w {
			return true
		}
	}
	return false
}

func identByte(c byte) bool {
	return c == '_' || c == '$' || c >= 0x80 || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// tokenize splits SQL into words, values and operators; ok is false on anything
// unterminated or commented (pg_stat_statements text has neither).
func tokenize(q string) (out []token, ok bool) {
	depth := 0
	for i := 0; i < len(q); {
		c := q[i]
		start := i
		switch {
		case c == ' ' || c == '\t' || c == '\n' || c == '\r':
			i++
			continue
		case strings.HasPrefix(q[i:], "--") || strings.HasPrefix(q[i:], "/*"):
			return nil, false
		case c == '\'' || c == '"':
			var b strings.Builder
			for i++; ; i++ {
				if i >= len(q) {
					return nil, false
				}
				if q[i] == c {
					if i+1 < len(q) && q[i+1] == c {
						i++
					} else {
						break
					}
				}
				b.WriteByte(q[i])
			}
			i++
			if c == '\'' {
				out = append(out, token{s: "?", depth: depth})
			} else {
				out = append(out, token{s: b.String(), quote: true, depth: depth})
			}
			continue
		case identByte(c):
			for i < len(q) && (identByte(q[i]) || q[i] == '.' && c >= '0' && c <= '9') {
				i++
			}
			s := strings.ToLower(q[start:i])
			if s[0] == '$' || s[0] >= '0' && s[0] <= '9' {
				s = "?"
			}
			out = append(out, token{s: s, depth: depth})
			continue
		case c == '(':
			out = append(out, token{s: "(", depth: depth})
			depth++
		case c == ')':
			depth--
			if depth < 0 {
				return nil, false
			}
			out = append(out, token{s: ")", depth: depth})
		case strings.IndexByte("<>=!~*+-/%&|^@#:", c) >= 0:
			for i < len(q) && strings.IndexByte("<>=!~*+-/%&|^@#:", q[i]) >= 0 {
				i++
			}
			out = append(out, token{s: q[start:i], depth: depth})
			continue
		default:
			out = append(out, token{s: string(c), depth: depth})
		}
		i++
	}
	return out, depth == 0
}

var clauseWords = []string{"from", "where", "group", "having", "window", "order", "limit", "offset", "fetch", "for", "union", "intersect", "except", "returning", "set", "using"}

// readShape reads one SELECT, UPDATE or DELETE.
func readShape(q string) shape {
	give := func(why string) shape { return shape{reason: why} }
	ts, ok := tokenize(q)
	if !ok || len(ts) < 4 {
		return give("text not understood or truncated")
	}
	verb := ts[0].s
	if !ts[0].is("select", "update", "delete") {
		return give("not a plain SELECT, UPDATE or DELETE")
	}
	// Top-level clauses, each running to the next clause word.
	clause := map[string][]token{}
	name, start := verb, 1
	for i := 1; i <= len(ts); i++ {
		if i < len(ts) && (ts[i].depth != 0 || !ts[i].is(clauseWords...) || name == "from" && ts[i].is("using")) {
			continue
		}
		if _, dup := clause[name]; dup {
			return give("more than one query block")
		}
		clause[name] = ts[start:i]
		if i < len(ts) {
			name, start = ts[i].s, i+1
		}
	}
	for _, w := range []string{"union", "intersect", "except", "group", "having", "window"} {
		if _, found := clause[w]; found {
			return give("grouping and set operations are left to a plan")
		}
	}
	from := clause["from"]
	if verb == "update" {
		if from != nil {
			return give("UPDATE ... FROM is left to a plan")
		}
		from = clause["update"]
	}
	var sh shape
	conds, ok := sh.readFrom(from)
	if !ok || len(sh.tables) == 0 {
		return give("FROM list not understood")
	}
	if where, found := clause["where"]; found {
		conds = append(conds, where)
	}
	for _, cond := range conds {
		if !sh.readCond(cond) {
			return give("the condition uses OR or an expression")
		}
	}
	if verb == "select" {
		_, limited := clause["limit"]
		_, fetch := clause["fetch"]
		sh.readOrder(clause["order"], clause["select"], limited || fetch)
	}
	return sh
}

// readFrom fills tables and returns the ON conditions.
func (sh *shape) readFrom(ts []token) (conds [][]token, ok bool) {
	for i := 0; i < len(ts); {
		for i < len(ts) && ts[i].is("only", ",", "join", "inner", "left", "right", "full", "outer", "cross") {
			i++
		}
		if i >= len(ts) || ts[i].depth != 0 || !isIdent(ts[i]) {
			return nil, false // subquery, function, LATERAL, VALUES
		}
		t := shapeTable{name: ts[i].s}
		i++
		if i+1 < len(ts) && ts[i].is(".") {
			t.schema, t.name = t.name, ts[i+1].s
			i += 2
		}
		if i < len(ts) && ts[i].is("(") {
			return nil, false
		}
		if i < len(ts) && ts[i].is("as") {
			i++
		}
		t.alias = t.name
		if i < len(ts) && isIdent(ts[i]) && !ts[i].is("on", "using", "join", "inner", "left", "right", "full", "cross", "natural", "tablesample") {
			t.alias = ts[i].s
			i++
		}
		sh.tables = append(sh.tables, t)
		if i < len(ts) && ts[i].is("on") {
			start := i + 1
			for i++; i < len(ts) && !(ts[i].depth == 0 && ts[i].is("join", "inner", "left", "right", "full", "cross", ",")); i++ {
			}
			conds = append(conds, ts[start:i])
		} else if i < len(ts) && !ts[i].is(",", "join", "inner", "left", "right", "full", "cross") {
			return nil, false
		}
	}
	return conds, true
}

func isIdent(t token) bool {
	return t.quote || t.s != "?" && t.s != "" && identByte(t.s[0])
}

// readCond splits a condition on top-level AND and keeps the parts an index can
// use. It fails on OR; a part it cannot read is simply not used.
func (sh *shape) readCond(ts []token) bool {
	for len(ts) >= 2 && ts[0].is("(") && closes(ts) {
		ts = ts[1 : len(ts)-1]
	}
	if len(ts) == 0 {
		return true
	}
	level := ts[0].depth
	for _, t := range ts {
		level = min(level, t.depth)
	}
	var parts [][]token
	start, between := 0, false
	for i, t := range ts {
		if t.depth != level {
			continue
		}
		switch {
		case t.is("or"):
			return false
		case t.is("between"):
			between = true
		case t.is("and") && between:
			between = false
		case t.is("and"):
			parts = append(parts, ts[start:i])
			start = i + 1
		}
	}
	if len(parts) == 0 && start == 0 {
		sh.readPredicate(ts)
		return true
	}
	for _, p := range append(parts, ts[start:]) {
		sh.readCond(p) // an OR beside other ANDed parts only filters further
	}
	return true
}

// closes reports whether the first "(" is matched by the last token.
func closes(ts []token) bool {
	if !ts[len(ts)-1].is(")") || ts[len(ts)-1].depth != ts[0].depth {
		return false
	}
	for _, t := range ts[1 : len(ts)-1] {
		if t.depth == ts[0].depth {
			return false
		}
	}
	return true
}

func (sh *shape) readPredicate(ts []token) {
	t, col, rest := sh.column(ts)
	if t == nil || len(rest) == 0 {
		// value = column
		if len(ts) >= 3 && ts[0].is("?") {
			for i, x := range ts {
				if x.is("=", "<", ">", "<=", ">=") && isValue(ts[:i]) {
					if t, col, rest = sh.column(ts[i+1:]); t != nil && len(rest) == 0 {
						t.use(col, x.is("="))
					}
					return
				}
			}
		}
		return
	}
	op, arg := rest[0], rest[1:]
	switch {
	case op.is("="):
		if len(arg) >= 2 && arg[0].is("any") && isValue(arg[1:]) || isValue(arg) {
			t.use(col, true)
		} else if o, ocol, tail := sh.column(arg); o != nil && len(tail) == 0 && o != t {
			t.join, o.join = appendNew(t.join, col), appendNew(o.join, ocol)
		}
	case op.is("in") && isValue(arg):
		t.use(col, true)
	case op.is("is") && len(arg) == 1 && arg[0].is("null"):
		t.use(col, true)
	case op.is("<", ">", "<=", ">=") && isValue(arg):
		t.use(col, false)
	case op.is("between"):
		t.use(col, false)
	}
}

func (t *shapeTable) use(col string, eq bool) {
	if eq {
		t.eq = appendNew(t.eq, col)
	} else {
		t.rng = appendNew(t.rng, col)
	}
}

func appendNew(list []string, s string) []string {
	for _, x := range list {
		if x == s {
			return list
		}
	}
	return append(list, s)
}

// isValue accepts parameters, casts of them and simple arithmetic on them —
// anything without a column in it. now() and friends count; other calls do not.
func isValue(ts []token) bool {
	seen := false
	for i, t := range ts {
		switch {
		case t.is("?", "true", "false", "null", "current_date", "current_timestamp", "now"):
			seen = true
		case i > 0 && ts[i-1].is("::"), t.is("(", ")", ",", "::", "+", "-", "*", "/", "[", "]", "array", "interval", "date", "timestamp", "timestamptz"):
		case i > 1 && ts[i-2].is("::") && t.is("with", "without", "varying", "precision"):
		default:
			return false
		}
	}
	return seen
}

// column reads [qualifier.]column at the start of ts and finds its table. An
// unqualified name is only accepted when there is a single table.
func (sh *shape) column(ts []token) (*shapeTable, string, []token) {
	if len(ts) == 0 || !isIdent(ts[0]) {
		return nil, "", nil
	}
	if len(ts) >= 3 && ts[1].is(".") && isIdent(ts[2]) {
		if len(ts) >= 5 && ts[3].is(".") { // schema.table.column
			for i := range sh.tables {
				if t := &sh.tables[i]; t.schema == ts[0].s && t.alias == ts[2].s && t.alias == t.name {
					return t, ts[4].s, ts[5:]
				}
			}
			return nil, "", nil
		}
		for i := range sh.tables {
			if sh.tables[i].alias == ts[0].s {
				return &sh.tables[i], ts[2].s, ts[3:]
			}
		}
		return nil, "", nil
	}
	if len(sh.tables) != 1 || len(ts) > 1 && ts[1].is("(", ".") {
		return nil, "", nil
	}
	return &sh.tables[0], ts[0].s, ts[1:]
}

// readOrder accepts ORDER BY only when every key is a column of one table and
// not an output alias of the SELECT list.
func (sh *shape) readOrder(ts, sel []token, limited bool) {
	if len(ts) == 0 || !ts[0].is("by") {
		return
	}
	alias := map[string]bool{}
	for i, t := range sel {
		if t.is("as") && i+1 < len(sel) {
			alias[sel[i+1].s] = true
		}
	}
	var owner *shapeTable
	var keys []shapeKey
	for ts = ts[1:]; len(ts) > 0; {
		end := 0
		for end < len(ts) && !(ts[end].depth == 0 && ts[end].is(",")) {
			end++
		}
		t, col, rest := sh.column(ts[:end])
		if t == nil || owner != nil && t != owner || alias[col] && !(end >= 3 && ts[1].is(".")) {
			return
		}
		key := shapeKey{column: col}
		if len(rest) > 0 {
			key.desc = rest[0].is("desc")
			if !rest[0].is("asc", "desc") || len(rest) > 1 { // NULLS FIRST/LAST: left to a plan
				return
			}
		}
		owner, keys = t, append(keys, key)
		if end == len(ts) {
			break
		}
		ts = ts[end+1:]
	}
	if owner != nil {
		owner.order, owner.limited = keys, limited
	}
}
