package conn

import (
	"net/url"
	"regexp"
	"strings"
)

// Privacy is enforced here, in code — not in docs. pg_stat_activity.query carries
// raw SQL including literal values (a PII vector). pg_stat_statements normalizes
// DML parameters to $1 — BUT it stores UTILITY statements VERBATIM: CREATE USER …
// PASSWORD 'secret', ALTER ROLE … PASSWORD, COPY … FROM PROGRAM '…', DO $$…$$ all
// keep their literals. So "pgss text is safe" is FALSE; both pg_stat_activity and
// pg_stat_statements text pass through ScrubQueryText before entering a Context.
// (ScrubQueryText preserves $N placeholders so normalized DML is unharmed.)

var (
	reEmail  = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reUUID   = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	reNumber = regexp.MustCompile(`\b\d+(?:\.\d+)?\b`)
	// A $N placeholder (from pg_stat_statements normalization) OR a bare numeric
	// literal. The alternation matches $N first, so the replace func sees it whole
	// and preserves it — we scrub bare literals but must keep normalized
	// placeholders intact, because ScrubQueryText now also runs over pgss text
	// (utility statements like DO blocks are stored VERBATIM by pgss, not
	// normalized, so they can carry real literals).
	reNumberOrPlaceholder = regexp.MustCompile(`\$\d+|\b\d+(?:\.\d+)?\b`)
	// Spellings no word boundary ends: 1e5, 1.5e-3, 0x1f, 1_000.
	reOddNumber = regexp.MustCompile(`(^|[^\pL\pN_$])(?:\d[\d_]*(?:\.[\d_]*)?[eE][+-]?\d+|\d[0-9A-Za-z_.]*)`)

	// Connection-string passwords: `?password=…` in a URL's query (libpq accepts
	// it there as well as in the userinfo) and `password=…` in keyword form.
	reURLQueryPassword = regexp.MustCompile(`(?i)(^|&)password=[^&]*`)
	reKeywordPassword  = regexp.MustCompile(`(?i)(password\s*=\s*)('[^']*'|"[^"]*"|\S+)`)
)

// ScrubQueryText removes literal values from raw SQL so no customer data can
// leave the machine via a query string. Order matters: comments (free text no
// shape regex catches) and quoted regions first, as they may contain
// emails/uuids/numbers we'd otherwise leave a trace of, then the remaining bare
// identifiers-shaped-like-PII, then loose numbers.
func ScrubQueryText(sql string) string {
	if sql == "" {
		return sql
	}
	s := scrubQuoted(sql)
	s = reEmail.ReplaceAllLiteralString(s, "?")
	s = reUUID.ReplaceAllLiteralString(s, "?")
	parts := strings.Split(s, `"`)
	for i := 0; i < len(parts); i += 2 { // odd parts are quoted identifiers
		parts[i] = reOddNumber.ReplaceAllString(parts[i], "${1}?")
	}
	return reNumberOrPlaceholder.ReplaceAllStringFunc(strings.Join(parts, `"`), func(m string) string {
		if m[0] == '$' { // keep $N pg_stat_statements placeholders
			return m
		}
		return "?"
	})
}

// scrubQuoted replaces every comment body, string and dollar-quoted region with
// a marker. One lexer, not a regex per kind: `--` inside a string isn't a
// comment, `'` inside a comment or an identifier isn't a string, and a
// dollar-quoted body may hold other dollar quotes. Text can be cut short (by
// track_activity_query_size); what an unclosed opening starts is dropped to the
// end, so it fails closed.
func scrubQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		switch {
		case c == '-' && i+1 < n && s[i+1] == '-':
			b.WriteString("-- ?")
			for i += 2; i < n && s[i] != '\n' && s[i] != '\r'; i++ {
			}
		case c == '/' && i+1 < n && s[i+1] == '*':
			depth := 1
			for i += 2; i < n && depth > 0; i++ {
				if s[i] == '/' && i+1 < n && s[i+1] == '*' {
					depth, i = depth+1, i+1
				} else if s[i] == '*' && i+1 < n && s[i+1] == '/' {
					depth, i = depth-1, i+1
				}
			}
			b.WriteString("/* ? */")
		case c == '\'' || (c == 'E' || c == 'e') && i+1 < n && s[i+1] == '\'' && (i == 0 || !isIdentChar(s[i-1])):
			end := stringEnd(s, i)
			if end < 0 {
				b.WriteString("'?…")
				return b.String()
			}
			b.WriteString("'?'")
			i = end
		case c == '"':
			end := quoteEnd(s, i, false)
			if end < 0 { // never closed: not an identifier, so keep reading what follows
				end = i + 1
			}
			b.WriteString(s[i:end])
			i = end
		case c == '$' && (i == 0 || !isIdentChar(s[i-1])):
			tag, ok := dollarTag(s[i:])
			if !ok {
				b.WriteByte(c)
				i++
				continue
			}
			end := strings.Index(s[i+len(tag):], tag)
			if end < 0 {
				b.WriteString("$REDACTED…")
				return b.String()
			}
			b.WriteString("$REDACTED$")
			i += end + 2*len(tag)
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// quoteEnd returns the index after the quote closing the one at s[i], or -1. A
// doubled quote stays inside, as does a backslash-escaped one when escapes is on.
func quoteEnd(s string, i int, escapes bool) int {
	q := s[i]
	for i++; i < len(s); i++ {
		switch {
		case escapes && s[i] == '\\':
			i++
		case s[i] == q && i+1 < len(s) && s[i+1] == q:
			i++
		case s[i] == q:
			return i + 1
		}
	}
	return -1
}

// stringEnd is quoteEnd for a string that may start with E. After white space
// with a line break another quote continues the same string, escapes included.
func stringEnd(s string, i int) int {
	escapes := s[i] != '\''
	if escapes {
		i++
	}
	end := quoteEnd(s, i, escapes)
	for escapes && end >= 0 {
		rest := strings.TrimLeft(s[end:], " \t\r\n\f\v")
		next := len(s) - len(rest)
		if !strings.HasPrefix(rest, "'") || !strings.ContainsAny(s[end:next], "\r\n") {
			break
		}
		end = quoteEnd(s, next, true)
	}
	return end
}

// dollarTag returns the $tag$ (or $$) opening s. `$1` is a parameter, not a quote.
func dollarTag(s string) (string, bool) {
	for j := 1; j < len(s); j++ {
		switch c := s[j]; {
		case c == '$':
			return s[:j+1], true
		case c == '_' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80:
		case c >= '0' && c <= '9' && j > 1:
		default:
			return "", false
		}
	}
	return "", false
}

func isIdentChar(c byte) bool {
	return c == '_' || c == '$' || c >= '0' && c <= '9' || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80
}

// Greedy up to the last "@" before a space: a password may hold an unescaped one.
var reEmbeddedURLPassword = regexp.MustCompile(`(?i)(postgres(?:ql)?://[^\s:/@]*:)\S*@`)

// RedactConnString returns a connection string safe to print in logs, errors,
// and JSON: the password is replaced with "REDACTED". Accepts URL form
// (postgres://user:pass@host/db, or ?password=… in the query) and best-effort
// keyword form (password=...).
func RedactConnString(cs string) string {
	if cs == "" {
		return cs
	}
	if u, err := url.Parse(cs); err == nil && (u.Scheme == "postgres" || u.Scheme == "postgresql") {
		if _, hasPw := u.User.Password(); hasPw {
			u.User = url.UserPassword(u.User.Username(), "REDACTED")
		}
		u.RawQuery = reURLQueryPassword.ReplaceAllString(u.RawQuery, "${1}password=REDACTED")
		return u.String()
	}
	// A URL inside other text, such as an error message or an object name.
	cs = reEmbeddedURLPassword.ReplaceAllString(cs, "${1}REDACTED@")
	// keyword/DSN form: password=secret or password='secret'
	return reKeywordPassword.ReplaceAllString(cs, `${1}REDACTED`)
}

// Server error text quotes data in its own syntax: DETAIL "Key (cols)=(values)",
// "Failing row contains (values)", and messages ending `type X: "value"`.
var (
	reErrKey     = regexp.MustCompile(`(Key \([^)]*\)=\()[\s\S]*?(\) (?:already exists|is not present|is still referenced|conflicts)[^\n]*)`)
	reErrKeyTail = regexp.MustCompile(`(Key \([^)]*\)=\()[\s\S]*$`)
	reErrRow     = regexp.MustCompile(`(Failing row contains \()[\s\S]*(\))`)
	reErrValue   = regexp.MustCompile(`((?:invalid input (?:syntax|value) for (?:type|enum) [^:]+|value [^:]* out of range[^:]*|malformed [^:]+ literal): )"[\s\S]*"`)
)

// ScrubErrorText removes row values from server error messages and details,
// then applies ScrubQueryText for any SQL they quote.
func ScrubErrorText(s string) string {
	if s == "" {
		return s
	}
	s = reErrKey.ReplaceAllString(s, "${1}?${2}")
	if !strings.Contains(s, "=(?)") {
		s = reErrKeyTail.ReplaceAllString(s, "${1}?)")
	}
	s = reErrRow.ReplaceAllString(s, "${1}?${2}")
	s = reErrValue.ReplaceAllString(s, `${1}"?"`)
	return ScrubQueryText(s)
}
