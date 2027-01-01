package pglog

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MaxRecordBytes bounds one log record. A longer one is skipped and counted.
const MaxRecordBytes = 1 << 20

// Record is one complete log record with every field kept apart, so that the
// classifier never has to guess which part of a text is SQL. It is raw: it stays
// inside the process that parsed it.
type Record struct {
	Time      time.Time
	Severity  string
	SQLState  string
	Message   string
	Statement string
	Context   string
	Detail    string
	User      string
	Database  string
	App       string
	Backend   string
	PID       int
	Session   string
	Line      int64
	QueryID   string
}

// Counts says what was read and what could not be used. Nothing is dropped
// without being counted.
type Counts struct {
	Records     int64 `json:"records"`
	Malformed   int64 `json:"malformed"`     // torn, foreign or undecodable lines
	Oversized   int64 `json:"oversized"`     // longer than MaxRecordBytes
	BadTime     int64 `json:"bad_timestamp"` // no usable time, so no place in history
	BadEncoding int64 `json:"bad_encoding"`  // kept, with the invalid bytes replaced
}

// Options tell a Scanner what the log files do not say themselves.
type Options struct {
	// Zone is the server's log_timezone; it gives abbreviations such as CEST
	// their offset. nil accepts only UTC, GMT and numeric offsets.
	Zone *time.Location
	// LinePrefix is the server's log_line_prefix. Empty means recognise the
	// common ones.
	LinePrefix string
}

// Scanner cuts a byte stream into records. Chunks may end anywhere, also inside
// a multi-byte character.
type Scanner struct {
	Counts
	format  Format
	zone    *time.Location
	prefix  *linePrefix
	buf     []byte // bytes of the record being read
	scanned int    // buf[:scanned] holds no line end that was not looked at
	quotes  int    // csv: double quotes in buf[:scanned]
	base    int64  // stream offset of buf[0]
	skip    bool   // inside an oversized or torn record: resynchronize
}

// NewScanner reads one file of the given format. offset is where data will start
// in that file; resync drops input up to the first line that begins a record.
func NewScanner(f Format, o Options, offset int64, resync bool) (*Scanner, error) {
	s := &Scanner{format: f, zone: o.Zone, base: offset, skip: resync}
	if f == FormatStderr && o.LinePrefix != "" {
		var err error
		if s.prefix, err = compilePrefix(o.LinePrefix); err != nil {
			return nil, err
		}
	}
	return s, nil
}

// Offset is where reading can resume without losing or repeating a record.
func (s *Scanner) Offset() int64 { return s.base }

// Feed adds a chunk and returns the records it completed.
func (s *Scanner) Feed(chunk []byte) (out []Record) {
	s.buf = append(s.buf, chunk...)
	for {
		i := bytes.IndexByte(s.buf[s.scanned:], '\n')
		if i < 0 {
			break
		}
		start, end := s.scanned, s.scanned+i+1
		line := s.buf[start:end]
		if s.skip {
			if !s.begins(line) {
				s.drop(end)
				continue
			}
			s.skip = false
		}
		switch s.format {
		case FormatJSON:
			out = s.emit(out, end)
		case FormatCSV:
			s.scanned, s.quotes = end, s.quotes+bytes.Count(line, []byte{'"'})
			if s.quotes%2 == 0 {
				out = s.emit(out, end)
			}
		default:
			if start > 0 && s.begins(line) {
				out = s.emit(out, start)
				end -= start
			}
			s.scanned = end
		}
		if s.scanned > MaxRecordBytes {
			s.oversized(s.scanned)
		}
	}
	if len(s.buf) > MaxRecordBytes {
		s.oversized(len(s.buf))
	}
	return out
}

// oversized gives up on the first n bytes and looks for the next record.
func (s *Scanner) oversized(n int) {
	if !s.skip {
		s.Oversized++
	}
	s.skip = true
	s.drop(n)
}

func (s *Scanner) drop(n int) {
	s.base += int64(n)
	s.buf = append(s.buf[:0], s.buf[n:]...)
	s.scanned, s.quotes = 0, 0
}

// Flush returns the record still open. Call it when the file stopped growing;
// final also gives up on a last line without a line end.
func (s *Scanner) Flush(final bool) (out []Record) {
	if final && len(s.buf) > s.scanned {
		if s.skip {
			s.drop(len(s.buf))
			return nil
		}
		s.scanned = len(s.buf)
	}
	if s.scanned == 0 || (s.format == FormatCSV && !final) {
		return nil
	}
	return s.emit(nil, s.scanned)
}

// begins reports whether a line starts a record.
func (s *Scanner) begins(line []byte) bool {
	switch s.format {
	case FormatJSON:
		return line[0] == '{'
	case FormatCSV:
		return reTimestampStart.Match(line)
	}
	if line[0] == '\t' {
		return false // PostgreSQL indents every further line of a message
	}
	_, sev, _, ok := s.splitLine(string(line))
	return ok && !isContinuationSeverity(sev)
}

func (s *Scanner) emit(out []Record, n int) []Record {
	raw := string(s.buf[:n])
	s.drop(n)
	if n > MaxRecordBytes {
		s.Oversized++
		return out
	}
	if strings.TrimSpace(raw) == "" {
		return out
	}
	if !utf8.ValidString(raw) || strings.ContainsRune(raw, 0) {
		s.BadEncoding++
		raw = strings.ReplaceAll(strings.ToValidUTF8(raw, "�"), "\x00", "")
	}
	var r Record
	var stamp string
	var ok bool
	switch s.format {
	case FormatJSON:
		r, stamp, ok = recordJSON(raw)
	case FormatCSV:
		r, stamp, ok = recordCSV(raw)
	default:
		r, stamp, ok = s.recordStderr(raw)
	}
	if !ok {
		s.Malformed++
		return out
	}
	if r.Time, ok = s.time(stamp); !ok {
		s.BadTime++
		return out
	}
	if r.Database == "[unknown]" {
		r.Database = ""
	}
	if r.QueryID == "0" {
		r.QueryID = ""
	}
	if r.SQLState == "00000" {
		r.SQLState = ""
	}
	s.Records++
	return append(out, r)
}

// time reads "2006-01-02 15:04:05.000 ZONE" or an epoch (%n). An abbreviation
// Go does not know would silently count as UTC, so it is refused.
func (s *Scanner) time(v string) (time.Time, bool) {
	if !strings.Contains(v, " ") {
		sec, err := strconv.ParseFloat(v, 64)
		return time.UnixMilli(int64(sec * 1000)).UTC(), err == nil && sec > 0
	}
	i := strings.LastIndexByte(v, ' ')
	zone := v[i+1:]
	if zone == "" {
		return time.Time{}, false
	}
	layout := "MST"
	if zone[0] == '+' || zone[0] == '-' {
		layout = "-07:00"[:min(len(zone), 6)]
		if len(zone) == 5 {
			layout = "-0700"
		}
	}
	loc := s.zone
	if loc == nil {
		loc = time.UTC
	}
	t, err := time.ParseInLocation("2006-01-02 15:04:05 "+layout, v, loc) // accepts fractions
	if err != nil {
		return time.Time{}, false
	}
	if _, off := t.Zone(); layout == "MST" && off == 0 && zone != "UTC" && zone != "GMT" {
		if name, _ := t.In(loc).Zone(); name != zone {
			return time.Time{}, false
		}
	}
	return t.UTC(), true
}

func recordJSON(raw string) (Record, string, bool) {
	var j struct {
		jsonLine
		State   string      `json:"state_code"`
		Session string      `json:"session_id"`
		Line    int64       `json:"line_num"`
		Backend string      `json:"backend_type"`
		QueryID json.Number `json:"query_id"`
	}
	if err := json.Unmarshal([]byte(raw), &j); err != nil || j.Severity == "" {
		return Record{}, "", false
	}
	return Record{Severity: j.Severity, SQLState: j.State, Message: j.Message, Statement: j.Statement, Context: j.Context, Detail: j.Detail,
		User: j.User, Database: j.DBName, App: j.AppName, Backend: j.Backend, PID: j.PID, Session: j.Session, Line: j.Line,
		QueryID: j.QueryID.String()}, j.Timestamp, true
}

func recordCSV(raw string) (Record, string, bool) {
	r := csv.NewReader(strings.NewReader(raw))
	r.FieldsPerRecord = -1
	f, err := r.Read()
	if err != nil || len(f) < 23 { // the columns every supported version has
		return Record{}, "", false
	}
	if len(f) < 26 {
		f = append(f, "", "", "")
	}
	pid, _ := strconv.Atoi(f[csvPID])
	line, _ := strconv.ParseInt(f[6], 10, 64)
	return Record{Severity: f[csvSeverity], SQLState: f[12], Message: f[csvMessage], Detail: f[csvDetail], Context: f[18], Statement: f[csvQuery],
		User: f[csvUser], Database: f[csvDatabase], App: f[csvAppName], Backend: f[23], PID: pid, Session: f[5], Line: line,
		QueryID: f[25]}, f[csvTime], f[csvSeverity] != ""
}

var (
	reStderrTime = regexp.MustCompile(`\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}(?:\.\d{1,6})? (?:[A-Za-z]{1,6}|[+-]\d{2}(?::?\d{2})?)\b`)
	reStderrDB   = regexp.MustCompile(`\bdb=([^,\s]+)`)
	reStderrUser = regexp.MustCompile(`\buser=([^,\s]+)`)
	reStderrApp  = regexp.MustCompile(`\bapp=([^,\s]+)`)
)

// splitLine cuts one stderr line into prefix, severity and text.
func (s *Scanner) splitLine(line string) (prefix, sev, rest string, ok bool) {
	line = strings.TrimRight(line, "\r\n")
	if s.prefix != nil {
		m := s.prefix.re.FindStringSubmatchIndex(line)
		if m == nil {
			return "", "", "", false
		}
		sm := reSeverityStart.FindStringSubmatch(line[m[3]:])
		return line, sm[1], sm[2], true
	}
	m := reStderrLine.FindStringSubmatch(line)
	if m == nil {
		return "", "", "", false
	}
	return m[1], m[2], m[3], true
}

var reSeverityStart = regexp.MustCompile(
	`^(DEBUG[1-5]?|INFO|NOTICE|WARNING|ERROR|LOG|FATAL|PANIC|DETAIL|HINT|STATEMENT|CONTEXT|QUERY|LOCATION):\s{1,2}(.*)$`)

// reVerboseState is the SQLSTATE that log_error_verbosity = verbose writes before
// the message. Only PostgreSQL's own classes count: "ORDER: ..." is a message.
var reVerboseState = regexp.MustCompile(`^(?:[0-57][0-9A-Z]|F0|HV|P0|XX)[0-9A-Z]{3}: `)

func (s *Scanner) recordStderr(raw string) (r Record, stamp string, ok bool) {
	field, ignored := &r.Message, ""
	for i, line := range strings.Split(strings.TrimRight(raw, "\r\n"), "\n") {
		line = strings.TrimSuffix(line, "\r")
		if strings.HasPrefix(line, "\t") {
			*field += "\n" + line[1:]
			continue
		}
		prefix, sev, rest, found := s.splitLine(line)
		if i == 0 {
			if !found || isContinuationSeverity(sev) {
				return r, "", false
			}
			r.Severity, r.Message = sev, rest
			stamp = s.readPrefix(prefix, &r)
			if m := reVerboseState.FindString(rest); m != "" {
				r.SQLState, r.Message = m[:5], rest[len(m):]
			}
			continue
		}
		if !found {
			continue // another program writing to the same stream
		}
		switch sev {
		case "DETAIL":
			field = &r.Detail
		case "CONTEXT":
			field = &r.Context
		case "STATEMENT":
			field = &r.Statement
		default:
			field = &ignored
		}
		*field = rest
	}
	return r, stamp, true
}

func (s *Scanner) readPrefix(p string, r *Record) (stamp string) {
	if s.prefix != nil {
		return s.prefix.read(p, r)
	}
	stamp = reStderrTime.FindString(p)
	if m := rePrefixPID.FindStringSubmatch(p); m != nil {
		r.PID, _ = strconv.Atoi(m[1])
	}
	if m := rePrefixUserDB.FindStringSubmatch(p); m != nil {
		r.User, r.Database = m[1], m[2]
	} else if m := reStderrDB.FindStringSubmatch(p); m != nil {
		r.Database = m[1]
	}
	if m := reStderrUser.FindStringSubmatch(p); m != nil {
		r.User = m[1]
	}
	if m := reStderrApp.FindStringSubmatch(p); m != nil {
		r.App = m[1]
	}
	return stamp
}

// linePrefix reads lines written with one known log_line_prefix.
type linePrefix struct{ re *regexp.Regexp }

var prefixFields = map[byte]string{
	'm': `(?P<time>\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2}\.\d+ \S+?)`, 't': `(?P<time>\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \S+?)`,
	'n': `(?P<time>\d+\.\d+)`, 'p': `(?P<pid>\d+)`, 'P': `\d*`, 'u': `(?P<user>.*?)`, 'd': `(?P<db>.*?)`, 'a': `(?P<app>.*?)`,
	'c': `(?P<session>[0-9a-f]+\.[0-9a-f]+)`, 'l': `(?P<line>\d+)`, 'e': `(?P<state>[0-9A-Z]{5})`, 'Q': `(?P<query>-?\d+)`, 'b': `(?P<backend>.*?)`,
	's': `\d{4}-\d{2}-\d{2} \d{2}:\d{2}:\d{2} \S+?`, 'v': `[\d/]*`, 'x': `\d+`, '%': `%`,
}

func compilePrefix(p string) (*linePrefix, error) {
	var b strings.Builder
	b.WriteString("^(?P<prefix>")
	depth, seen := 0, map[byte]bool{}
	for i := 0; i < len(p); i++ {
		if p[i] != '%' {
			b.WriteString(regexp.QuoteMeta(p[i : i+1]))
			continue
		}
		i++
		pad := i
		for i < len(p) && (p[i] == '-' || p[i] >= '0' && p[i] <= '9') {
			i++
		}
		if i == len(p) {
			break
		}
		c := p[i]
		if c == 'q' { // background processes stop here
			b.WriteString("(?:")
			depth++
			continue
		}
		f, known := prefixFields[c]
		if !known { // %r, %h, %i and escapes of later versions
			f = `.*?`
		}
		if seen[c] || (seen['m'] || seen['t'] || seen['n']) && (c == 'm' || c == 't' || c == 'n') {
			f = regexp.MustCompile(`\?P<\w+>`).ReplaceAllString(f, "?:")
		}
		seen[c] = true
		if pad != i {
			f = ` *` + f + ` *`
		}
		b.WriteString(f)
	}
	b.WriteString(strings.Repeat(")?", depth))
	b.WriteString(`)(?:DEBUG[1-5]?|INFO|NOTICE|WARNING|ERROR|LOG|FATAL|PANIC|DETAIL|HINT|STATEMENT|CONTEXT|QUERY|LOCATION):  `)
	if !seen['m'] && !seen['t'] && !seen['n'] {
		return nil, fmt.Errorf("log_line_prefix has no timestamp (%%m, %%t or %%n), so its events cannot be placed in time")
	}
	re, err := regexp.Compile(b.String())
	if err != nil {
		return nil, fmt.Errorf("log_line_prefix cannot be read back: %w", err)
	}
	return &linePrefix{re: re}, nil
}

func (l *linePrefix) read(p string, r *Record) (stamp string) {
	m := l.re.FindStringSubmatch(p)
	if m == nil {
		return ""
	}
	for i, name := range l.re.SubexpNames() {
		switch v := m[i]; name {
		case "time":
			stamp = v
		case "pid":
			r.PID, _ = strconv.Atoi(v)
		case "user":
			r.User = v
		case "db":
			r.Database = v
		case "app":
			r.App = v
		case "session":
			r.Session = v
		case "line":
			r.Line, _ = strconv.ParseInt(v, 10, 64)
		case "state":
			r.SQLState = v
		case "query":
			r.QueryID = v
		case "backend":
			r.Backend = v
		}
	}
	return stamp
}
