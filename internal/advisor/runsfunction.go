package advisor

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/pgrundev/pggo"

	"github.com/pgrundev/pgbot/internal/conn"
)

// RunsFunctionError refuses a statement whose planning alone would run a
// function of the application, as PGBot's role. Without a name, the text has a
// quoted name PGBot cannot read, which may be such a call.
type RunsFunctionError struct{ Name string }

func (e *RunsFunctionError) Error() string {
	if e.Name == "" {
		return `not planned: the query has a quoted name pgbot cannot read (U&"…" or a doubled quote), so it cannot tell whether planning would run a function`
	}
	return fmt.Sprintf("not planned: PostgreSQL would run the function %s, which is not its own, while planning this query (IMMUTABLE and STABLE functions with constant arguments are evaluated then)", e.Name)
}

// RefuseFunctionRun returns a *RunsFunctionError when planning query could run
// a user-defined function: the planner evaluates an IMMUTABLE call with constant
// arguments, and a STABLE one to estimate rows. It reads the text only, so a
// function behind a view, an operator, a domain, a policy or an index
// expression is not seen. Functions in C or built in are trusted: only a
// superuser can create one.
func RefuseFunctionRun(ctx context.Context, tx *pggo.Tx, query string) error {
	names, readable := constantCalls(query)
	if !readable {
		return &RunsFunctionError{}
	}
	if len(names) == 0 {
		return nil
	}
	rows, err := tx.Query(ctx, conn.Tag(`
		SELECT quote_ident(n.nspname) || '.' || quote_ident(p.proname)
		FROM pg_catalog.pg_proc p
		JOIN pg_catalog.pg_namespace n ON n.oid = p.pronamespace
		JOIN pg_catalog.pg_language l ON l.oid = p.prolang
		WHERE p.proname::text = ANY($1)
		  AND n.nspname NOT IN ('pg_catalog', 'information_schema')
		  AND p.provolatile <> 'v' AND NOT p.proretset
		  AND l.lanname NOT IN ('internal', 'c')
		ORDER BY 1 LIMIT 1`), names)
	if err != nil {
		return err
	}
	defer rows.Close()
	name := ""
	for rows.Next() {
		if err := rows.Scan(&name); err != nil {
			return err
		}
	}
	if err := rows.Err(); err != nil || name == "" {
		return err
	}
	return &RunsFunctionError{Name: name}
}

var (
	reWord = regexp.MustCompile(`[A-Za-z_\x{80}-\x{10FFFF}][A-Za-z0-9_$\x{80}-\x{10FFFF}]*`)
	// A first argument that is only a placeholder or a column, maybe with a cast.
	reOpenArg = regexp.MustCompile(`^\(\s*(?:\$\d+|([A-Za-z_][A-Za-z0-9_$]*)(?:\s*\.\s*[A-Za-z_][A-Za-z0-9_$]*)*)\s*(?:::\s*[A-Za-z_][A-Za-z0-9_. ]*)?[,)]`)
	// Words that look like a column and are constant while planning.
	constantWords = []string{"true", "false", "null", "user", "current_catalog", "current_date", "current_role", "current_schema",
		"current_time", "current_timestamp", "current_user", "localtime", "localtimestamp", "session_user", "system_user"}
)

// constantCalls names what the text may call with constant arguments. It does
// not parse SQL: words in literals and comments count too, which can only refuse
// too much. readable is false for names it cannot spell (U&"…", a doubled quote).
func constantCalls(q string) (names []string, readable bool) {
	if strings.Contains(strings.ToLower(q), `u&"`) || strings.Contains(q, `""`) {
		return nil, false
	}
	add := func(name, rest string) {
		rest = strings.TrimLeft(rest, " \t\r\n\f\v")
		comment := strings.HasPrefix(rest, "/*") || strings.HasPrefix(rest, "--")
		if !comment && !strings.HasPrefix(rest, "(") {
			return
		}
		if m := reOpenArg.FindStringSubmatch(rest); m != nil && !slices.Contains(constantWords, strings.ToLower(m[1])) {
			return
		}
		for len(name) > 63 { // as PostgreSQL cuts identifiers, on a character boundary
			r := []rune(name)
			name = string(r[:len(r)-1])
		}
		if !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	for _, m := range reWord.FindAllStringIndex(q, -1) {
		add(strings.ToLower(q[m[0]:m[1]]), q[m[1]:])
	}
	// Every pair of neighbouring quotes, whichever of them opens the name.
	for start, i := -1, 0; i < len(q); i++ {
		if q[i] != '"' {
			continue
		}
		if start >= 0 {
			add(q[start+1:i], q[i+1:])
		}
		start = i
	}
	return names, true
}
