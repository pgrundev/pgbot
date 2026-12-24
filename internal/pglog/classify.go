package pglog

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/telemetry"
)

// Event categories. A record that fits none stays CategoryUnknown.
const (
	CategoryError         = "error"
	CategoryAuth          = "authentication"
	CategorySlowStatement = "slow_statement"
	CategoryDeadlock      = "deadlock"
	CategoryLockWait      = "lock_wait"
	CategoryTempFile      = "temp_file"
	CategoryCheckpoint    = "checkpoint"
	CategoryAutovacuum    = "autovacuum"
	CategoryDisconnect    = "disconnect"
	CategoryRecovery      = "recovery"
	CategoryCancel        = "cancellation"
	CategoryPlan          = "auto_explain"
	CategoryUnknown       = "unknown"
)

// Categories lists them for help texts and filters.
var Categories = []string{CategoryError, CategoryAuth, CategorySlowStatement, CategoryDeadlock, CategoryLockWait, CategoryTempFile,
	CategoryCheckpoint, CategoryAutovacuum, CategoryDisconnect, CategoryRecovery, CategoryCancel, CategoryPlan, CategoryUnknown}

// Scopes of an event.
const (
	ScopeDatabase = "database"
	ScopeCluster  = "cluster"
)

// Ingest turns records into events that may be stored and sent. Its output holds
// no message text: summaries are fixed sentences filled with numbers, SQLSTATEs,
// object names of this database and scrubbed SQL.
type Ingest struct {
	// Database is the monitored one. Records naming another are discarded.
	Database   string
	VersionNum int
	// Cluster keeps records that name no database. They can stem from any
	// database of the server, so this is the operator's choice.
	Cluster bool
	// Own reports records caused by PGBot's own connections. May be nil.
	Own func(Record) bool
	// From and To limit what is kept, when set: [From, To).
	From, To time.Time

	Left LeftOut

	// Identical records at one instant that have no session or line number are
	// numbered. newest is the latest instant, in milliseconds.
	ordinal map[string]ordinal
	newest  int64
}

// LeftOut counts the well-formed records that were not kept, and why.
type LeftOut struct {
	OtherDatabase int64 `json:"other_database"`
	Cluster       int64 `json:"cluster_scope"`
	Own           int64 `json:"pgbot"`
	Routine       int64 `json:"routine"` // connections, statement logging
	OutOfRange    int64 `json:"out_of_range"`
	BadPlans      int64 `json:"unreadable_plans"`
}

var (
	reDuration     = regexp.MustCompile(`^duration: ([\d.]+) ms(.*)`)
	reLogSQL       = regexp.MustCompile(`^  (?:(?:parse|bind|execute|execute fetch from) [^:]*|statement): ((?s).*)$`)
	reTempFile     = regexp.MustCompile(`^temporary file: path .*, size (\d+)$`)
	reLockWait     = regexp.MustCompile(`^process \d+ (still waiting for|acquired|detected deadlock while waiting for|avoided deadlock for) (\w+) on .* after ([\d.]+) ms`)
	reHolders      = regexp.MustCompile(`^Process(?:es)? holding the lock: ([\d, ]+)\. Wait queue`)
	reAutovacuum   = regexp.MustCompile(`^automatic (aggressive )?(vacuum|analyze)(?: to prevent wraparound)? of table "([^"]+)"`)
	reVacContext   = regexp.MustCompile(`automatic (?:vacuum|analyze) of table "([^"]+)"`)
	reElapsed      = regexp.MustCompile(`elapsed: ([\d.]+) s`)
	reCheckpoint   = regexp.MustCompile(`^(checkpoint|restartpoint) complete:(?: [a-z -]+:)? wrote (\d+) buffers`) // 19: "complete: fast force wait: wrote"
	reCheckTimes   = regexp.MustCompile(`write=([\d.]+) s, sync=([\d.]+) s, total=([\d.]+) s`)
	reCheckOften   = regexp.MustCompile(`^checkpoints are occurring too frequently \((\d+) seconds? apart\)`)
	reSessionTime  = regexp.MustCompile(`^disconnection: session time: (\d+):(\d+):([\d.]+) `)
	reCrash        = regexp.MustCompile(`^(?:server process|client backend|[a-z -]+ process) \(PID \d+\) was terminated by signal (\d+)`)
	reConstraint   = regexp.MustCompile(` constraint "([^"]{1,63})"`)
	reSQLStateForm = regexp.MustCompile(`^[0-9A-Z]{5}$`)
)

// recovery maps the start of an instance-level message to what is recorded.
var recovery = []struct{ start, summary string }{
	{"starting PostgreSQL", "server starting"},
	{"database system is ready to accept", "server ready to accept connections"},
	{"database system was shut down", "started after a clean shutdown"},
	{"database system was interrupted", "started after an interruption: the last shutdown was not clean"},
	{"database system was not properly shut down", "automatic crash recovery"},
	{"database system is shut down", "server shut down"},
	{"received smart shutdown request", "smart shutdown requested"},
	{"received fast shutdown request", "fast shutdown requested"},
	{"received immediate shutdown request", "immediate shutdown requested"},
	{"terminating any other active server processes", "all sessions ended after a server process crashed"},
	{"all server processes terminated; reinitializing", "server reinitializing after a crash"},
	{"redo starts at", "WAL replay started"},
	{"redo done at", "WAL replay finished"},
	{"entering standby mode", "entering standby mode"},
	{"consistent recovery state reached", "consistent recovery state reached"},
	{"archive recovery complete", "archive recovery complete"},
	{"selected new timeline", "new timeline selected (promotion)"},
	{"received promote request", "promotion requested"},
}

// routine records say nothing about an incident, and a busy server writes
// thousands a second.
var routine = []string{"connection received: ", "connection authenticated: ", "connection authorized: ", "connection ready: ",
	"replication connection authorized: ", "statement: ", "execute ", "AUDIT: "}

// states names the SQLSTATEs worth reading without a table; the rest are shown
// by their class.
var states = map[string]string{
	"23502": "not-null violation", "23503": "foreign-key violation", "23505": "unique violation", "23514": "check violation",
	"23P01": "exclusion violation", "40001": "serialization failure", "40P01": "deadlock detected", "42P01": "undefined table",
	"42703": "undefined column", "42501": "insufficient privilege", "42601": "syntax error", "53100": "disk full",
	"53200": "out of memory", "53300": "too many connections", "55P03": "lock not available", "57014": "statement canceled",
	"57P01": "session ended by an administrator", "57P02": "session ended by a crash", "57P03": "server not accepting connections",
	"57P05": "idle session timeout", "25P02": "statement in an aborted transaction", "25P03": "idle in transaction timeout",
	"25P04": "transaction timeout", "22012": "division by zero", "22P02": "invalid text representation", "28P01": "wrong password",
	"28000": "invalid authorization", "3D000": "no such database", "XX000": "internal error", "XX001": "data corrupted", "XX002": "index corrupted",
}

var stateClasses = map[string]string{
	"08": "connection exception", "0A": "feature not supported", "21": "cardinality violation", "22": "data exception",
	"23": "integrity constraint violation", "25": "invalid transaction state", "28": "invalid authorization", "40": "transaction rollback",
	"42": "syntax error or access rule violation", "53": "insufficient resources", "54": "program limit exceeded",
	"55": "object not in prerequisite state", "57": "operator intervention", "58": "system error", "P0": "PL/pgSQL error", "XX": "internal error",
}

// Add classifies one record. ok is false when it is not kept.
func (g *Ingest) Add(r Record) (ev telemetry.LogEvent, pl *telemetry.PlanRecord, ok bool) {
	if !g.From.IsZero() && r.Time.Before(g.From) || !g.To.IsZero() && !r.Time.Before(g.To) {
		g.Left.OutOfRange++
		return ev, nil, false
	}
	scope := g.scope(r)
	switch {
	case scope == "":
		g.Left.OtherDatabase++
		return ev, nil, false
	case strings.HasPrefix(r.App, "pgbot") || strings.Contains(r.Message, conn.MarkerFamily) || strings.Contains(r.Statement, conn.MarkerFamily) ||
		strings.Contains(r.Message, "application_name=pgbot") || g.Own != nil && g.Own(r):
		g.Left.Own++
		return ev, nil, false
	case r.Severity == "LOG" && hasAnyPrefix(r.Message, routine), strings.HasPrefix(r.Severity, "DEBUG"):
		g.Left.Routine++
		return ev, nil, false
	case scope == ScopeCluster && !g.Cluster:
		g.Left.Cluster++
		return ev, nil, false
	}
	ev = telemetry.LogEvent{At: r.Time, Severity: r.Severity, PID: r.PID, Scope: scope, Count: 1}
	if reSQLStateForm.MatchString(r.SQLState) {
		ev.SQLState = r.SQLState
	}
	if scope == ScopeDatabase {
		ev.QueryID = r.QueryID
	}
	pl = g.classify(r, &ev)
	ev.EventID = g.id(r, ev)
	return ev, pl, true
}

// scope says whose record it is; "" means another database's.
func (g *Ingest) scope(r Record) string {
	if r.Database != "" {
		if r.Database == g.Database {
			return ScopeDatabase
		}
		return ""
	}
	// Autovacuum workers log no database field, but their table is written as
	// database.schema.table.
	for _, s := range []string{r.Message, r.Context} {
		m := reVacContext.FindStringSubmatch(s)
		if m == nil {
			continue
		}
		if g.table(m[1]) != "" {
			return ScopeDatabase
		}
		return ""
	}
	return ScopeCluster
}

// table strips this database's name from "db.schema.table", or returns "".
func (g *Ingest) table(full string) string {
	t, ok := strings.CutPrefix(full, g.Database+".")
	if g.Database == "" || !ok || strings.Count(t, ".") != 1 {
		return ""
	}
	return t
}

func (g *Ingest) classify(r Record, ev *telemetry.LogEvent) (pl *telemetry.PlanRecord) {
	set := func(category, format string, a ...any) { ev.Category, ev.Summary = category, fmt.Sprintf(format, a...) }
	value := func(name, v string) float64 {
		f, err := strconv.ParseFloat(v, 64)
		if err != nil {
			return 0
		}
		if ev.Values == nil {
			ev.Values = map[string]float64{}
		}
		ev.Values[name] = f
		return f
	}
	msg := r.Message

	switch r.Severity {
	case "ERROR", "FATAL", "PANIC":
		g.classifyError(r, ev, set)
		return nil
	}
	if m := reDuration.FindStringSubmatch(msg); m != nil {
		ms, rest := value("duration_ms", m[1]), msg[len("duration: ")+len(m[1])+len(" ms"):]
		if body, isPlan := strings.CutPrefix(rest, "  plan:\n"); isPlan {
			set(CategoryPlan, "statement took %.0f ms; plan captured", ms)
			if pl = g.plan(r, ev, body, ms); pl == nil {
				g.Left.BadPlans++
				ev.Summary = fmt.Sprintf("statement took %.0f ms; its plan was not usable (auto_explain.log_format must be json)", ms)
			}
			return pl
		}
		set(CategorySlowStatement, "statement took %.0f ms", ms)
		if m := reLogSQL.FindStringSubmatch(rest); m != nil {
			g.statement(ev, m[1])
		}
		return nil
	}
	if m := reTempFile.FindStringSubmatch(msg); m != nil {
		set(CategoryTempFile, "temporary file of %.1f MB", value("temp_bytes", m[1])/(1<<20))
		g.statement(ev, r.Statement)
		return nil
	}
	if m := reLockWait.FindStringSubmatch(msg); m != nil {
		set(CategoryLockWait, "%s %s after %.0f ms", m[1], m[2], value("wait_ms", m[3]))
		if h := reHolders.FindStringSubmatch(r.Detail); h != nil && strings.TrimSpace(h[1]) != "" {
			ev.Summary += ", held by process " + h[1]
		}
		g.statement(ev, r.Statement)
		return nil
	}
	if m := reAutovacuum.FindStringSubmatch(msg); m != nil {
		set(CategoryAutovacuum, "automatic %s%s of %s", m[1], m[2], g.table(m[3]))
		if e := reElapsed.FindStringSubmatch(msg + r.Detail); e != nil {
			value("elapsed_s", e[1])
		}
		return nil
	}
	if m := reCheckpoint.FindStringSubmatch(msg); m != nil {
		set(CategoryCheckpoint, "%s complete: %.0f buffers written", m[1], value("buffers", m[2]))
		if t := reCheckTimes.FindStringSubmatch(msg); t != nil {
			value("write_s", t[1])
			value("sync_s", t[2])
			ev.Summary += fmt.Sprintf(" in %.1f s", value("total_s", t[3]))
		}
		return nil
	}
	if m := reCheckOften.FindStringSubmatch(msg); m != nil {
		set(CategoryCheckpoint, "checkpoints are too frequent: %.0f s apart", value("apart_s", m[1]))
		return nil
	}
	if m := reSessionTime.FindStringSubmatch(msg); m != nil {
		h, _ := strconv.ParseFloat(m[1], 64)
		mi, _ := strconv.ParseFloat(m[2], 64)
		sec, _ := strconv.ParseFloat(m[3], 64)
		ev.Values = map[string]float64{"session_s": h*3600 + mi*60 + sec}
		set(CategoryDisconnect, "session ended after %.0f s", ev.Values["session_s"])
		return nil
	}
	if m := reCrash.FindStringSubmatch(msg); m != nil {
		set(CategoryRecovery, "a server process was terminated by signal %.0f", value("signal", m[1]))
		return nil
	}
	switch {
	case strings.HasPrefix(msg, "checkpoint starting"), strings.HasPrefix(msg, "restartpoint starting"):
		set(CategoryCheckpoint, "checkpoint started")
		return nil
	case strings.HasPrefix(msg, "could not receive data from client"), strings.HasPrefix(msg, "could not send data to client"),
		strings.HasPrefix(msg, "unexpected EOF on client connection"):
		set(CategoryDisconnect, "client connection lost")
		if strings.Contains(msg, "open transaction") {
			ev.Summary += " with an open transaction"
		}
		return nil
	}
	for _, x := range recovery {
		if strings.HasPrefix(msg, x.start) {
			set(CategoryRecovery, "%s", x.summary)
			return nil
		}
	}
	set(CategoryUnknown, "unrecognized %s record", r.Severity)
	return nil
}

func (g *Ingest) classifyError(r Record, ev *telemetry.LogEvent, set func(category, format string, a ...any)) {
	code := ev.SQLState
	if code == "" { // the plain text format carries it only if the prefix has %e
		code = stateFromText(r.Message)
	}
	name := states[code]
	if name == "" && len(code) == 5 {
		name = stateClasses[code[:2]]
	}
	if name == "" {
		name = "server error"
	}
	switch {
	case code == "40P01":
		set(CategoryDeadlock, "%s", name)
	case strings.HasPrefix(code, "28"):
		set(CategoryAuth, "connection refused: %s", name)
		return // the statement, if any, is the client's login
	case code == "57014", code == "25P03", code == "25P04":
		reason := ""
		for _, w := range []string{"statement timeout", "lock timeout", "user request", "conflict with recovery"} {
			if strings.HasSuffix(r.Message, "due to "+w) {
				reason = " (" + w + ")"
			}
		}
		set(CategoryCancel, "%s%s", name, reason)
	case code == "57P01", code == "57P05":
		set(CategoryDisconnect, "%s", name)
	case code == "57P02", code == "57P03":
		set(CategoryRecovery, "%s", name)
	default:
		set(CategoryError, "%s", name)
	}
	if m := reConstraint.FindStringSubmatch(r.Message); m != nil && strings.HasPrefix(ev.SQLState, "23") && ev.Scope == ScopeDatabase {
		ev.Summary += " on " + m[1]
	}
	if parsed(ev.SQLState) {
		g.statement(ev, r.Statement)
	}
}

// parsed says that an error with this SQLSTATE arose after PostgreSQL accepted
// the statement's syntax. The scrubber relies on that: in `it's 'secret'` a
// stray quote turns literals into what looks like names.
func parsed(state string) bool {
	switch state {
	case "", "42601", "22021", "22P05", "42622", "22025", "22019":
		return false
	}
	switch state[:2] {
	case "22", "23", "40", "42", "53", "55", "57":
		return true
	}
	return false
}

// stateFromText recovers the few SQLSTATEs that matter for the category from the
// untranslated message.
func stateFromText(msg string) string {
	for _, x := range []struct{ start, code string }{
		{"deadlock detected", "40P01"}, {"password authentication failed", "28P01"}, {"no pg_hba.conf entry", "28000"},
		{"Peer authentication failed", "28000"}, {"canceling statement due to", "57014"},
		{"canceling autovacuum task", "57014"}, {"terminating connection due to administrator", "57P01"},
		{"terminating connection due to idle-session", "57P05"}, {"terminating connection due to idle-in-transaction", "25P03"},
		{"the database system is", "57P03"}, {"duplicate key value violates", "23505"}, {"sorry, too many clients", "53300"},
		{"remaining connection slots", "53300"}, {"could not serialize access", "40001"}, {"out of memory", "53200"}} {
		if strings.HasPrefix(msg, x.start) {
			return x.code
		}
	}
	return ""
}

const maxSummarySQL = 300

// statement adds scrubbed SQL to the summary, for this database only.
func (g *Ingest) statement(ev *telemetry.LogEvent, sql string) {
	if ev.Scope != ScopeDatabase || strings.TrimSpace(sql) == "" {
		return
	}
	text := strings.Join(strings.Fields(conn.ScrubStatement(sql)), " ")
	if r := []rune(text); len(r) > maxSummarySQL {
		text = string(r[:maxSummarySQL]) + "…"
	}
	ev.Summary += ": " + text
}

// plan imports an auto_explain document. A plan names tables, so it is kept only
// when the record proves which database it is from.
func (g *Ingest) plan(r Record, ev *telemetry.LogEvent, body string, ms float64) *telemetry.PlanRecord {
	if ev.Scope != ScopeDatabase || !strings.HasPrefix(strings.TrimSpace(body), "{") {
		return nil
	}
	doc, err := plan.Import([]byte(body), plan.ImportOptions{ObservedAt: r.Time, Source: plan.SourceAutoExplain, VersionNum: g.VersionNum, QueryID: r.QueryID})
	if err != nil {
		return nil
	}
	doc.DurationMS = &ms
	rec, err := doc.Record()
	if err != nil {
		return nil
	}
	ev.PlanID, ev.QueryID = rec.PlanID, rec.QueryID
	return &rec
}

// id identifies the record, so that reading it twice, or once from the CSV file
// and once from the JSON file, stores it once. It is built from metadata only.
func (g *Ingest) id(r Record, ev telemetry.LogEvent) string {
	key := fmt.Sprintf("%d|%s|%d", r.Time.UnixMilli(), r.Session, r.Line)
	if r.Session == "" || r.Line == 0 {
		key = fmt.Sprintf("%d|%d|%s|%s|%s", r.Time.UnixMilli(), r.PID, ev.Severity, ev.Category, ev.Summary)
		key += "|" + strconv.Itoa(g.number(key, r.Time.UnixMilli()))
	}
	h := sha256.Sum256([]byte("pgbot-log-event-v1|" + key))
	return hex.EncodeToString(h[:12])
}

type ordinal struct {
	At int64 `json:"at"`
	N  int   `json:"n"`
}

// Processes write their records in a slightly different order than they stamp
// them, so an instant is not over with the first later record.
const (
	ordinalKeepMS = 5000
	ordinalSaveMS = 200  // what a restart can fall into
	ordinalSaved  = 1000 // at most
)

func (g *Ingest) number(key string, at int64) int {
	h := sha256.Sum256([]byte(key))
	k := hex.EncodeToString(h[:8])
	if g.ordinal == nil {
		g.ordinal = map[string]ordinal{}
	}
	if at/ordinalKeepMS > g.newest/ordinalKeepMS {
		for k, o := range g.ordinal {
			if o.At < at-ordinalKeepMS {
				delete(g.ordinal, k)
			}
		}
	}
	g.newest = max(g.newest, at)
	o := ordinal{at, g.ordinal[k].N + 1}
	g.ordinal[k] = o
	return o.N
}

// Save adds the numbers of the last instants to a cursor from Tail.Cursor, for
// Resume. Tail itself ignores them.
func (g *Ingest) Save(cursor string) string {
	var c map[string]json.RawMessage
	if json.Unmarshal([]byte(cursor), &c) != nil || c == nil {
		return cursor
	}
	last := map[string]ordinal{}
	for k, o := range g.ordinal {
		if o.At >= g.newest-ordinalSaveMS && len(last) < ordinalSaved {
			last[k] = o
		}
	}
	if len(last) == 0 {
		return cursor
	}
	c["ordinals"], _ = json.Marshal(last)
	b, _ := json.Marshal(c)
	return string(b)
}

// Resume takes the numbers back from a cursor.
func (g *Ingest) Resume(cursor string) {
	var c struct {
		Ordinals map[string]ordinal `json:"ordinals"`
	}
	if json.Unmarshal([]byte(cursor), &c) != nil {
		return
	}
	g.ordinal = c.Ordinals
	for _, o := range c.Ordinals {
		g.newest = max(g.newest, o.At)
	}
}

func hasAnyPrefix(s string, ps []string) bool {
	for _, p := range ps {
		if strings.HasPrefix(s, p) {
			return true
		}
	}
	return false
}
