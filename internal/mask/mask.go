// Package mask makes an inspection fit to leave the machine: `monitor run`
// sends, prints and stores only documents that went through Context.
//
// Names of roles, applications, standbys and prepared transactions, and the
// constants in index definitions, become numbered placeholders. The same value
// has the same number within one document, so two things that differ stay
// different; the number is a position, not a hash. Names of databases, schemas,
// tables, columns, indexes, slots, publications and subscriptions stay.
//
// The rule for every string field is in fields.go. A field without a rule is
// emptied, and TestEveryStringHasARule fails.
package mask

import (
	"fmt"
	"net/netip"
	"reflect"
	"regexp"
	"strconv"
	"strings"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/model"
)

// Context masks c in place, and the earlier run it was compared with by the same
// numbers. Masking again changes nothing. Call it before findings are computed:
// they quote the document, and are left alone here.
func Context(c *model.Context) {
	if c == nil {
		return
	}
	m := &masker{numbers: map[string]string{}, used: map[string]int{}}
	m.walk(reflect.ValueOf(c).Elem())
	if c.Baseline != nil && c.Baseline != c {
		m.walk(reflect.ValueOf(c.Baseline).Elem())
	}
}

type masker struct {
	numbers map[string]string // kind and value -> placeholder
	used    map[string]int    // kind -> highest number
}

func (m *masker) number(kind, value, format string) string {
	key := kind + "\x00" + value
	if m.numbers[key] == "" {
		m.used[kind]++
		m.numbers[key] = fmt.Sprintf(format, m.used[kind])
	}
	return m.numbers[key]
}

// name replaces one name, unless it is empty or a placeholder already.
func (m *masker) name(kind, value string) string {
	if value == "" || model.IsPlaceholder(value) {
		return value
	}
	return m.number(kind, value, "["+kind+" %d]")
}

// standby names a standby shown by its application name or else its address.
func (m *masker) standby(s string) string {
	if _, err := netip.ParseAddr(s); err == nil {
		return m.name("address", s)
	}
	return m.name("application", s)
}

func (m *masker) walk(v reflect.Value) {
	switch v.Kind() {
	case reflect.Pointer:
		if !v.IsNil() {
			m.walk(v.Elem())
		}
	case reflect.Slice:
		for i := range v.Len() {
			m.walk(v.Index(i))
		}
	case reflect.Struct:
		if v.Type().PkgPath() == "time" {
			return
		}
		m.special(v.Addr().Interface())
		for i := range v.NumField() {
			f := v.Type().Field(i)
			if f.Tag.Get("json") == "-" {
				continue
			}
			if holdsStrings(f.Type) {
				m.field(rules[v.Type().Name()+"."+f.Name], v.Field(i))
			} else {
				m.walk(v.Field(i))
			}
		}
	}
}

// holdsStrings is true for string, []string, *string and every map.
func holdsStrings(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	return t.Kind() == reflect.String || t.Kind() == reflect.Map || t.Kind() == reflect.Interface
}

func (m *masker) field(r rule, v reflect.Value) {
	if r == keep || r == derived || r == byRow {
		return
	}
	switch {
	case v.Kind() == reflect.String:
		v.SetString(m.apply(r, v.String()))
	case v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.String && r != "":
		for i := range v.Len() {
			v.Index(i).SetString(m.apply(r, v.Index(i).String()))
		}
	default: // no rule for it
		v.SetZero()
	}
}

func (m *masker) apply(r rule, s string) string {
	switch r {
	case role, application, address:
		return m.name(string(r), s)
	case statement:
		return conn.ScrubStatement(s)
	case expression:
		return m.sql(s)
	case reason:
		return Reason(s)
	case operator:
		if s != "" {
			return "(not sent: see .pgbot.toml on the collector's machine)"
		}
	}
	return ""
}

// special masks the fields whose meaning depends on their neighbours.
func (m *masker) special(row any) {
	switch x := row.(type) {
	case *model.Settings:
		m.settings(x.Overrides)
		m.settings(x.Params)
	case *model.TableStat:
		m.settings(x.StorageOptions)
	case *model.HorizonHolder:
		switch x.Source {
		case "standby_feedback":
			x.Holder = m.standby(x.Holder)
		case "prepared_xact":
			x.Holder = m.name("transaction", x.Holder)
		case "backend", "replication_slot": // a pid, a slot
		default:
			x.Holder = ""
		}
	case *model.Delta:
		if x.ID == "replication.standby_gone" {
			x.Subject = m.standby(x.Subject)
		}
	case *model.Event:
		kind, _, _ := strings.Cut(strings.TrimPrefix(x.Kind, "schema."), "_")
		switch {
		case x.Kind == "config.changed":
			x.Before, x.After = m.setting(x.Object, x.Before), m.setting(x.Object, x.After)
		case kind == "column", kind == "table", kind == "sequence", kind == "extension": // a type, a kind, a version
		default:
			x.Before, x.After = m.sql(x.Before), m.sql(x.After)
		}
	}
}

// sql replaces every string and number constant by $1, $2, ... Quoted names,
// words and placeholders stay. It reads what pg_get_indexdef and
// pg_get_constraintdef print; text it cannot follow is dropped from there on.
func (m *masker) sql(s string) string {
	var b strings.Builder
	constant := func(text string) { b.WriteString(m.number("constant", text, "$%d")) }
	for i := 0; i < len(s); {
		c, end := s[i], i+1
		switch {
		case c == '"':
			for end < len(s) && s[end] != '"' {
				end++
			}
			if end == len(s) {
				b.WriteString("…")
				return b.String()
			}
			end++
			b.WriteString(s[i:end])
		case c == '\'' || (c == 'E' || c == 'e' || c == 'B' || c == 'b' || c == 'X' || c == 'x') && end < len(s) && s[end] == '\'':
			escapes := c == 'E' || c == 'e'
			if c != '\'' {
				end++
			}
			closed := false
			for ; end < len(s) && !closed; end++ {
				switch {
				case escapes && s[end] == '\\':
					end++
				case s[end] != '\'':
				case end+1 < len(s) && s[end+1] == '\'':
					end++
				default:
					closed = true
				}
			}
			end = min(end, len(s))
			constant(s[i:end])
		case isDigit(c) || c == '.' && end < len(s) && isDigit(s[end]):
			for end < len(s) && (isWord(s[end]) || s[end] == '.' || (s[end] == '+' || s[end] == '-') && (s[end-1] == 'e' || s[end-1] == 'E')) {
				end++
			}
			constant(s[i:end])
		case c == '$' && end < len(s) && isDigit(s[end]): // masked before
			for end < len(s) && isDigit(s[end]) {
				end++
			}
			n, _ := strconv.Atoi(s[i+1 : end])
			m.used["constant"] = max(m.used["constant"], n)
			b.WriteString(s[i:end])
		case isWord(c):
			for end < len(s) && (isWord(s[end]) || s[end] == '$') {
				end++
			}
			b.WriteString(s[i:end])
		case c == '$', c == '/' && end < len(s) && s[end] == '*', c == '-' && end < len(s) && s[end] == '-':
			b.WriteString("…") // a dollar quote or a comment: never printed there
			return b.String()
		default:
			b.WriteByte(c)
		}
		i = end
	}
	return b.String()
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func isWord(c byte) bool {
	return c == '_' || isDigit(c) || c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 0x80
}

const set = "(set)" // a setting's value that is not sent

func (m *masker) settings(all map[string]string) {
	for name, v := range all {
		all[name] = m.setting(name, v)
	}
}

var (
	// A size, a duration, a number or a switch says nothing about anybody.
	rePlain   = regexp.MustCompile(`^(?:on|off|-?\d+(?:\.\d+)?(?:e[+-]?\d+)?\s?(?:B|kB|MB|GB|TB|us|ms|s|min|h|d)?)$`)
	reLibrary = regexp.MustCompile(`^[A-Za-z0-9_$, "-]*$`)
	reStandby = regexp.MustCompile(`"(?:[^"]|"")*"|[^\s(),"]+`)
)

// setting keeps numbers and switches, and words where the setting only takes
// PostgreSQL's own. Everything else is "(set)": commands, paths, connection
// strings, search paths, names, and whatever an extension or application defines.
func (m *masker) setting(name, value string) string {
	prefix, _, custom := strings.Cut(name, ".")
	switch {
	case value == "":
		return ""
	case name == "synchronous_standby_names": // standbys by application name
		return reStandby.ReplaceAllStringFunc(value, func(w string) string {
			_, err := strconv.Atoi(w)
			if u := strings.ToUpper(w); err == nil || u == "ANY" || u == "FIRST" || w == "*" {
				return w
			}
			w = strings.ReplaceAll(strings.Trim(w, `"`), `""`, `"`)
			return `"` + m.name("application", w) + `"`
		})
	case wordSettings[name]:
		return value
	case name == "shared_preload_libraries" || name == "session_preload_libraries":
		if reLibrary.MatchString(value) {
			return value
		}
	case !textSettings[name] && (!custom || extensionSettings[prefix]) && rePlain.MatchString(value):
		return value
	}
	return set
}

var (
	reQuotedWord = regexp.MustCompile(`"[^"]*"`)
	reKeyword    = regexp.MustCompile(`(?i)\b(user|role|host|hostaddr|database|dbname|application_name)(\s*=\s*)\S+`)
	reAddress    = regexp.MustCompile(`\b\d{1,3}(?:\.\d{1,3}){3}\b|\b[0-9A-Fa-f]{0,4}(?::[0-9A-Fa-f]{0,4}){3,7}\b`)
)

// Reason cleans an explanation, which can be an error of the server or the
// connection: what those quote is a name or a value.
func Reason(s string) string {
	s = conn.RedactConnString(s)
	if head, state, ok := strings.Cut(s, " (SQLSTATE"); ok {
		s = conn.ScrubErrorText(head) + " (SQLSTATE" + state
	}
	s = reQuotedWord.ReplaceAllString(s, `"…"`)
	s = reKeyword.ReplaceAllString(s, "$1$2…")
	return reAddress.ReplaceAllString(s, "[address]")
}
