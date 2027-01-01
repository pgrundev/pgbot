package analysis

import "strings"

// WritesTo reports whether a statement inserts into, updates, deletes from, merges
// into or loads a table (schema.name), also in a WITH query. The text is that of
// pg_stat_statements; one that is not understood writes to nothing. A name without a
// schema counts, because the search path is not known.
func WritesTo(text, table string) bool {
	schema, name, ok := strings.Cut(table, ".")
	ts, read := tokenize(text)
	if !ok || !read {
		return false
	}
	for i, t := range ts {
		at := 0
		switch next := i + 1; {
		case next >= len(ts):
		case t.is("insert", "merge") && ts[next].is("into"), t.is("delete") && ts[next].is("from"):
			at = next + 1
		case t.is("copy") && i == 0:
			at = next
		case t.is("update") && (i == 0 || !ts[i-1].is("for", "key", "do", "on")): // FOR UPDATE, DO UPDATE SET
			at = next
		}
		if at > 0 && at < len(ts) && ts[at].is("only") {
			at++
		}
		if at == 0 || at >= len(ts) || !isIdent(ts[at]) {
			continue
		}
		s, n, end := "", ts[at].s, at+1
		if at+2 < len(ts) && ts[at+1].is(".") {
			s, n, end = n, ts[at+2].s, at+3
		}
		if n != name || s != "" && s != schema {
			continue
		}
		if !t.is("copy") {
			return true
		}
		for ; end < len(ts); end++ { // COPY table (columns) FROM
			if ts[end].depth == 0 && ts[end].is("from", "to") {
				return ts[end].is("from")
			}
		}
	}
	return false
}

// Names reports whether a statement reads from or writes to a table (schema.name). As
// in WritesTo, a name without a schema counts and a text that is not understood names
// nothing.
func Names(text, table string) bool {
	schema, name, ok := strings.Cut(table, ".")
	ts, read := tokenize(text)
	if !ok || !read {
		return false
	}
	list := false // of FROM or USING
	for i, t := range ts {
		switch {
		case t.is("from", "using"):
			list = true
		case t.is("select", "where", "set", "on", "group", "order", "having", "limit", "values", "returning"):
			list = false
		}
		if at := i + 1; at < len(ts) && isIdent(ts[at]) && (t.is("from", "using", "join", "into", "update", "only", "copy") || list && t.is(",")) {
			if at+2 < len(ts) && ts[at+1].is(".") {
				if ts[at].s == schema && ts[at+2].s == name {
					return true
				}
			} else if ts[at].s == name {
				return true
			}
		}
	}
	return false
}
