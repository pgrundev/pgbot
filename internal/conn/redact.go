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
	reEmail = regexp.MustCompile(`[A-Za-z0-9._%+\-]+@[A-Za-z0-9.\-]+\.[A-Za-z]{2,}`)
	reUUID  = regexp.MustCompile(`\b[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}\b`)
	// A $N placeholder (from pg_stat_statements normalization) OR a bare numeric
	// literal. The alternation matches $N first, so the replace func sees it whole
	// and preserves it — we scrub bare literals but must keep normalized
	// placeholders intact, because ScrubQueryText now also runs over pgss text
	// (utility statements like DO blocks are stored VERBATIM by pgss, not
	// normalized, so they can carry real literals).
	reNumberOrPlaceholder = regexp.MustCompile(`\$\d+|\b0[xXoObB][0-9a-fA-F_]+\b|\b\d[\d_]*(?:\.\d[\d_]*)?(?:[eE][+-]?\d[\d_]*)?\b`)

	// Connection-string passwords: `?password=…` in a URL's query (libpq accepts
	// it there as well as in the userinfo) and `password=…` in keyword form.
	reURLQueryPassword = regexp.MustCompile(`(?i)(^|&)password=[^&]*`)
	reKeywordPassword  = regexp.MustCompile(`(?i)(password\s*=\s*)('[^']*'|"[^"]*"|\S+)`)
)

// ScrubQueryText removes literal values from raw SQL so no customer data can
// leave the machine via a query string: first comments and quoted texts, read the
// way the server reads them, then values of settings (see scrubSetValues), then
// what still looks like an address, an id or a number.
func ScrubQueryText(sql string) string {
	s := scrubSetValues(scrubQuoted(sql))
	s = reEmail.ReplaceAllLiteralString(s, "?")
	s = reUUID.ReplaceAllLiteralString(s, "?")
	return reNumberOrPlaceholder.ReplaceAllStringFunc(s, func(m string) string {
		if m[0] == '$' { // keep $N pg_stat_statements placeholders
			return m
		}
		return "?"
	})
}

var (
	reProseLiteral = regexp.MustCompile(`(^|[^\pL\pN_'])((?:[EeBbXxNn]|[Uu]&)?)'((?:[^']|'')*)('|$)(::regclass\b)?`)
	reProseDollar  = regexp.MustCompile(`(?s)\$(?:[A-Za-z_]\w*)?\$.*`)
	// Words and sizes that PGBot's own sentences quote.
	reProseOwn = regexp.MustCompile(`^(?:on|off|none|ddl|idle|temporarily|…|\?|\d+(?:\.\d+)?\s?(?:us|ms|s|min|h|d|B|kB|MB|GB|TB))$`)
)

// ScrubProse removes literals from a sentence that may quote SQL, or from SQL that
// PGBot composed. Numbers stay: there they are measurements. Text cut inside a literal
// is masked to its end, and so is everything from a dollar quote on. An apostrophe inside or after a word opens no literal.
func ScrubProse(s string) string {
	s = reProseDollar.ReplaceAllLiteralString(s, redactedBody)
	s = reProseLiteral.ReplaceAllStringFunc(s, func(m string) string {
		p := reProseLiteral.FindStringSubmatch(m)
		if p[5] != "" || p[4] != "" && reProseOwn.MatchString(p[3]) {
			return m
		}
		return p[1] + p[2] + "'?" + p[4]
	})
	return reEmail.ReplaceAllLiteralString(s, "?")
}

const redactedBody = "$REDACTED$"

// scrubQuoted replaces comments (`-- ?`, `/* ? */`), string literals ('?') and
// dollar-quoted texts. One pass, because what a quote means depends on what it
// stands in: `--` in a string is no comment, `'` in "it's" opens no string. Text
// cut short (by track_activity_query_size) can end inside any of them; that is
// masked to the end.
func scrubQuoted(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	n := len(s)
	for i := 0; i < n; {
		c := s[i]
		if (c == 'E' || c == 'e') && i+1 < n && s[i+1] == '\'' && (i == 0 || !isIdentChar(s[i-1])) {
			i++ // the E belongs to the literal
			continue
		}
		switch {
		case c == '-' && i+1 < n && s[i+1] == '-':
			for i < n && s[i] != '\n' && s[i] != '\r' {
				i++
			}
			b.WriteString("-- ?")
		case c == '/' && i+1 < n && s[i+1] == '*':
			depth, j := 1, i+2
			for j < n && depth > 0 {
				switch {
				case strings.HasPrefix(s[j:], "/*"):
					depth++
					j += 2
				case strings.HasPrefix(s[j:], "*/"):
					depth--
					j += 2
				default:
					j++
				}
			}
			b.WriteString("/* ? */")
			i = j
		case c == '\'':
			escapes := i > 0 && (s[i-1] == 'E' || s[i-1] == 'e') && (i < 2 || !isIdentChar(s[i-2]))
			end, closed := quoteEnd(s, i, escapes)
			// After white space with a line break a second literal continues the
			// first one, escapes included.
			for escapes && closed {
				rest := strings.TrimLeft(s[end:], " \t\r\n\f\v")
				next := n - len(rest)
				if !strings.HasPrefix(rest, "'") || !strings.ContainsAny(s[end:next], "\r\n") {
					break
				}
				end, closed = quoteEnd(s, next, true)
			}
			// With standard_conforming_strings off, \' does not end the string. The
			// setting is not known here, so nothing after it is trusted. A lone
			// backslash is what ESCAPE '\' looks like.
			if !closed || !escapes && end-i > 3 && s[end-2] == '\\' {
				b.WriteString("'?…")
				return b.String()
			}
			b.WriteString("'?'")
			i = end
		case c == '"':
			end, closed := quoteEnd(s, i, false)
			if !closed { // no identifier: keep reading what follows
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
			switch {
			case end >= 0:
				b.WriteString(redactedBody)
				i += end + 2*len(tag)
			case tag == redactedBody: // scrubbed before
				b.WriteString(tag)
				i += len(tag)
			default:
				b.WriteString("$REDACTED…")
				return b.String()
			}
		default:
			b.WriteByte(c)
			i++
		}
	}
	return b.String()
}

// quoteEnd returns the index after the text quoted from i on. A doubled quote
// stands for itself.
func quoteEnd(s string, i int, escapes bool) (end int, closed bool) {
	q := s[i]
	for j := i + 1; j < len(s); j++ {
		switch {
		case escapes && s[j] == '\\':
			j++
		case s[j] != q:
		case j+1 < len(s) && s[j+1] == q:
			j++
		default:
			return j + 1, true
		}
	}
	return len(s), false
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
