package conn

import "regexp"

// Server error text quotes data in its own syntax, not as SQL literals. Each
// pattern keeps the words around the value and drops the value. Where a value
// could contain the closing words itself, the match runs to the last of them;
// where the text was cut before them, to its end.
var errorValues = []struct {
	re   *regexp.Regexp
	with string
}{
	// DETAIL: Key (lower(name))=(value) already exists.
	{regexp.MustCompile(`(?s)(\b[Kk]ey \(.*?\)=\().*(\) (?:already exists|is not present|is still referenced|is duplicated|conflicts with))`), "${1}?${2}"},
	{regexp.MustCompile(`(?s)(\bexisting key \(.*?\)=\()(?:.*\)\.|.*)`), "${1}?)."},
	{regexp.MustCompile(`(?s)(\bKey \([^=]*\)=\()(?:[^?].*|\?[^)].*)$`), "${1}?)"},
	// DETAIL: Failing row contains (values). Partition key of the failing row contains (k) = (value).
	{regexp.MustCompile(`(?s)(\bFailing row contains \()(?:.*\)\.|.*)`), "${1}?)."},
	{regexp.MustCompile(`(?s)(\bfailing row contains \(.*?\) = \()(?:.*\)\.|.*)`), "${1}?)."},
	// invalid input syntax for type date: "value", malformed array literal: "value",
	// date/time field value out of range: "value"
	{regexp.MustCompile(`(?s)((?:invalid input|malformed|out of range)[^"]*: )"(?:.*"|.*)`), `${1}"?"`},
	{regexp.MustCompile(`(?s)(\b(?:invalid )?value )".*"( (?:is out of range|for ))`), `${1}"?"${2}`},
	{regexp.MustCompile(`(?s)(\btime zone )".*"( (?:not|is) )`), `${1}"?"${2}`},
	// invalid value for parameter "TimeZone": "value", parameter "my.token" changed to "value"
	{regexp.MustCompile(`(?s)(\bvalue for parameter "[^"]*": )".*"`), `${1}"?"`},
	{regexp.MustCompile(`(\bparameter "[^"]*" (?:cannot be )?changed to )"[^\n]*"`), `${1}"?"`},
	// DETAIL: Token "value" is invalid. CONTEXT: JSON data, line 1: {"a": value...
	{regexp.MustCompile(`(?s)(\bToken )".*"( is invalid)`), `${1}"?"${2}`},
	{regexp.MustCompile(`(\bfound )"[^\n]*"`), `${1}"?"`},
	{regexp.MustCompile(`(\bJSON data, line [^:\n]*: )[^\n]*`), "${1}?"},
	// CONTEXT: COPY t, line 1, column c: "value"
	{regexp.MustCompile(`(\bCOPY [^\n]*?, line \d+(?:, column [^\n]*?)?: )"[^\n]*`), `${1}"?"`},
}

// CONTEXT: SQL statement "INSERT ...". These quotes hold a statement, not a name.
var reErrorSQL = regexp.MustCompile(`(?ms)(\bSQL (?:statement|expression) |\bPL/pgSQL (?:assignment|expression) )"(.*?)("$|\z)`)

// ScrubErrorText removes row values from server error messages and details,
// then applies ScrubQueryText for any SQL they quote. Text that a function
// raises itself (RAISE) has no known form: only its literals and numbers go.
func ScrubErrorText(s string) string {
	if s == "" {
		return s
	}
	for _, v := range errorValues {
		s = v.re.ReplaceAllString(s, v.with)
	}
	s = reErrorSQL.ReplaceAllStringFunc(s, func(m string) string {
		p := reErrorSQL.FindStringSubmatch(m)
		return p[1] + `"` + ScrubQueryText(p[2]) + `"`
	})
	return ScrubQueryText(s)
}
