package conn

import (
	"regexp"
	"strings"
)

// A setting takes a value without quotes or in double quotes, where it looks like a
// name: SET my.token TO "abc", SET my.token = abc. Settings of an application can
// hold secrets, and which ones do is not known here, so every value is masked.
//
// These patterns read text that scrubQuoted has been through: literals are '?',
// comments are "-- ?" and "/* ? */".
const (
	setGap  = `(?:[\s\v]|-- \?[^\r\n]*|/\* \? \*/)`
	setName = `(?:"(?:[^"]|"")*"|[^\s\v"(),;=.]+)`
	setHead = setName + `(?:` + setGap + `*\.` + setGap + `*` + setName + `)*(?:` + setGap + `*=|` + setGap + `+TO\b)`

	// What the server log puts before a statement: "statement: ", "execute name: ",
	// also after a duration, and the fields of a pgaudit line.
	setLogHead = `(?:(?:duration:[^\r\n]*?\bms\s+)?(?:statement|(?:parse|bind|execute)\b[^:\r\n]*):\s*|AUDIT: (?:[^,\r\n]*,){7}"?)?`
)

var (
	reAnySet    = regexp.MustCompile(`(?i)\bset\b`)
	reSetValues = []*regexp.Regexp{
		regexp.MustCompile(`(?is)^(` + setLogHead + setGap + `*SET` + setGap + `+(?:(?:SESSION|LOCAL)` + setGap + `+)?(?:` +
			setHead + `|TIME` + setGap + `+ZONE\b))(.*)$`),
		regexp.MustCompile(`(?is)^(` + setLogHead + setGap + `*(?:ALTER|CREATE` + setGap + `+OR` + setGap + `+REPLACE|CREATE)` + setGap +
			`+(?:ROLE|USER|DATABASE|SYSTEM|FUNCTION|PROCEDURE|ROUTINE)\b.*?\bSET` + setGap + `+` + setHead + `)(.*)$`),
	}
	// A value with nothing left to hide.
	reSetMasked = regexp.MustCompile(`(?i)^(?:` + setGap + `|'\?'|\?|\$\d+|\bDEFAULT\b|,)*$`)
)

// scrubSetValues masks what a setting is set to, up to the end of the statement.
func scrubSetValues(s string) string {
	if !reAnySet.MatchString(s) {
		return s
	}
	parts := splitUnquoted(s)
	for i, p := range parts {
		for _, re := range reSetValues {
			m := re.FindStringSubmatch(p)
			if m == nil {
				continue
			}
			if !reSetMasked.MatchString(m[2]) {
				parts[i] = m[1] + " ?"
			}
			break
		}
	}
	return strings.Join(parts, ";")
}

// splitUnquoted cuts at semicolons outside double quotes. After a quote that never
// closes there is no cut, so what follows counts as part of the value.
func splitUnquoted(s string) (out []string) {
	start, quoted := 0, false
	for i := range len(s) {
		switch {
		case s[i] == '"':
			quoted = !quoted
		case s[i] == ';' && !quoted:
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	return append(out, s[start:])
}
