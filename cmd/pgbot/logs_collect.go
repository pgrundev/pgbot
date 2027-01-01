package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/pglog"
	"github.com/pgrundev/pgbot/internal/sampler"
	"github.com/pgrundev/pgbot/internal/telemetry"
	"github.com/pgrundev/pggo"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"
)

// logSourceFlags say where a server log is and how to read it.
type logSourceFlags struct {
	file     string
	server   bool
	timezone string
	prefix   string
	cluster  bool
}

func (f *logSourceFlags) register(fl *pflag.FlagSet) {
	fl.StringVar(&f.timezone, "log-timezone", "", "the server's log_timezone, e.g. Europe/Berlin, when timestamps use a local abbreviation")
	fl.StringVar(&f.prefix, "log-line-prefix", "", "the server's log_line_prefix, for plain text logs (default: recognise common ones)")
	fl.BoolVar(&f.cluster, "cluster-logs", false, "keep log records that name no database; they may stem from other databases of the server")
}

func (f *logSourceFlags) options() (o pglog.Options, err error) {
	o.LinePrefix = f.prefix
	if f.timezone != "" {
		if o.Zone, err = time.LoadLocation(f.timezone); err != nil {
			return o, usageErrf("--log-timezone %q: unknown time zone", f.timezone)
		}
	}
	return o, nil
}

// logBytesPerPoll bounds one read, so that a backlog is worked off in steps.
const logBytesPerPoll = 8 << 20

// logPoller feeds the collector from a server log.
type logPoller struct {
	f      logSourceFlags
	cursor func(target string) (string, error)
	files  pglog.Files
	tail   *pglog.Tail
	ingest *pglog.Ingest
	bad    int64
	served *conn.Target
}

func (p *logPoller) poll(ctx context.Context, t *conn.Target) (sampler.LogResult, error) {
	if p.tail == nil {
		if err := p.start(ctx, t); err != nil {
			return sampler.LogResult{}, err
		}
	}
	if p.f.server && p.served != t { // reconnected
		p.files.(*serverFiles).Target, p.served = t, t
	}
	own := map[int]bool{}
	for _, pid := range t.SelfPIDs() {
		own[int(pid)] = true
	}
	p.ingest.Own = func(r pglog.Record) bool { return own[r.PID] }
	recs, _, err := p.tail.Read(ctx, logBytesPerPoll)
	if err != nil {
		if status, reason := logStatus(err); status != "" {
			return sampler.LogResult{Status: status, Reason: reason}, nil
		}
		return sampler.LogResult{}, err
	}
	out := sampler.LogResult{Status: telemetry.StatusOK}
	for _, r := range recs {
		ev, pl, ok := p.ingest.Add(r)
		if ok {
			out.Events = append(out.Events, ev)
		}
		if pl != nil {
			out.Plans = append(out.Plans, *pl)
		}
	}
	out.Cursor = p.ingest.Save(p.tail.Cursor())
	c, lost := p.tail.Counts()
	bad := c.Malformed + c.Oversized + c.BadTime + lost
	out.Dropped, p.bad = bad-p.bad, bad
	var notes []string // without numbers: a status that changes at every poll is noise
	for _, x := range []struct {
		n    int64
		what string
	}{{c.Malformed, "unreadable records"}, {c.Oversized, "oversized records"}, {c.BadTime, "records without a usable time (set --log-timezone)"},
		{p.ingest.Left.Cluster, "records naming no database left out (--cluster-logs keeps them)"}, {lost, "a file vanished before its end was read"}} {
		if x.n > 0 {
			notes = append(notes, x.what)
		}
	}
	out.Reason = strings.Join(notes, "; ")
	return out, nil
}

// serverFiles lets the poller swap the connection under a running tail.
type serverFiles struct{ pglog.Server }

func (p *logPoller) start(ctx context.Context, t *conn.Target) error {
	// What the flags leave open, the server knows.
	f := p.f
	err := t.ReadOnlyTx(ctx, func(tx *pggo.Tx) error {
		var zone, prefix string
		if err := tx.QueryRow(ctx, conn.Tag(`SELECT current_setting('log_timezone'), current_setting('log_line_prefix')`)).Scan(&zone, &prefix); err != nil {
			return err
		}
		f.timezone, f.prefix = cmp.Or(f.timezone, zone), cmp.Or(f.prefix, prefix)
		return nil
	})
	if err != nil {
		return err
	}
	if _, err := time.LoadLocation(f.timezone); err != nil && p.f.timezone == "" {
		f.timezone = "" // a zone this machine has no data for; abbreviations then count as unusable
	}
	opt, err := f.options()
	if err != nil {
		return err
	}
	saved := ""
	if p.cursor != nil {
		if saved, err = p.cursor(targetFingerprint(t)); err != nil {
			return err
		}
	}
	if p.f.server {
		p.files, p.served = &serverFiles{pglog.Server{Target: t}}, t
	} else {
		p.files = pglog.Local{Path: p.f.file}
	}
	p.ingest = &pglog.Ingest{Database: t.Caps.Database, VersionNum: t.Caps.VersionNum, Cluster: p.f.cluster}
	p.ingest.Resume(saved)
	p.tail, err = pglog.NewTail(p.files, opt, saved, false)
	if err != nil && p.f.prefix == "" { // the server's prefix is unusable for its text log; other formats do not need it
		opt.LinePrefix = ""
		p.tail, err = pglog.NewTail(p.files, opt, saved, false)
	}
	return err
}

// logStatus explains the failures an operator can fix.
func logStatus(err error) (status, reason string) {
	var pg *pggo.PgError
	switch {
	case errors.As(err, &pg) && pg.Code == "42501":
		return telemetry.StatusDenied, "needs EXECUTE on pg_read_binary_file(text, bigint, bigint, boolean)"
	case errors.Is(err, pglog.ErrNoCollector):
		return telemetry.StatusUnsupported, "the server has no log collector (logging_collector is off)"
	case errors.Is(err, fs.ErrPermission):
		return telemetry.StatusDenied, "the log file is not readable by this user"
	case errors.Is(err, pglog.ErrNoLogFiles), errors.Is(err, fs.ErrNotExist):
		return telemetry.StatusError, "no log file at the configured path"
	}
	return "", ""
}

type logsImportFlags struct {
	src      logSourceFlags
	window   historyFlags
	database string
	format   string
	follow   bool
	noStore  bool
	jsonOut  bool
}

// newLogsImportCmd — `pgbot logs import`: read log files, never a database.
func newLogsImportCmd() *cobra.Command {
	var f logsImportFlags
	cmd := &cobra.Command{
		Use:   "import <file|directory|glob|->",
		Short: "Classify server log files offline and add them to the local history",
		Long: `Reads PostgreSQL log files (jsonlog, csvlog or plain text) without connecting to a
database: errors by SQLSTATE, failed logins, slow statements, deadlocks, lock waits,
temporary files, checkpoints, autovacuum, disconnects, restarts, cancellations and
auto_explain JSON plans.

Only sanitized events are kept: no message text, values, users or addresses. Records of
other databases are discarded; records that name no database are left out unless
--cluster-logs is given. Importing a file twice stores each event once, and so does
importing the JSON and the CSV log of one server. Plain text lacks the ids for that:
import it instead of the other two, not besides them.`,
		Example: `  pgbot logs import /var/log/postgresql/postgresql-17-main.log --last 24h
  zcat postgresql.json.gz | pgbot logs import - --format json
  pgbot history logs --last 24h`,
		Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return runLogsImport(cmd.Context(), os.Stdin, os.Stdout, args[0], f, time.Now())
		},
	}
	fl := cmd.Flags()
	f.src.register(fl)
	fl.StringVar(&f.format, "format", "", "format of standard input: json, csv or text (files: by extension)")
	fl.StringVar(&f.window.last, "last", "", "only events of this last period, e.g. 24h or 7d")
	fl.StringVar(&f.window.from, "from", "", "only events from here on (RFC 3339, or \"2006-01-02 15:04\" in UTC)")
	fl.StringVar(&f.window.to, "to", "", "only events before this")
	fl.StringVar(&f.window.opt.Target, "target", "", "the collected database these logs belong to, when the history holds several")
	fl.StringVar(&f.window.path, "history", "", "history file (default ~/.local/state/pgbot/history.db)")
	fl.StringVar(&f.database, "database", "", "database name, to classify without a history (with --no-store)")
	fl.BoolVar(&f.noStore, "no-store", false, "only count and print; store nothing")
	fl.BoolVarP(&f.follow, "follow", "f", false, "keep reading as the files grow and rotate")
	fl.BoolVar(&f.jsonOut, "json", false, "print the events as JSON, one per line, then the summary")
	return cmd
}

// importSummary is what `logs import` reports.
type importSummary struct {
	SchemaVersion string           `json:"logs_import_schema_version"`
	Database      string           `json:"database"`
	Read          pglog.Counts     `json:"read"`
	LeftOut       pglog.LeftOut    `json:"left_out"`
	ByCategory    map[string]int64 `json:"by_category"`
	BySeverity    map[string]int64 `json:"by_severity"`
	BySQLState    map[string]int64 `json:"by_sqlstate"`
	Events        int64            `json:"events"`
	Plans         int64            `json:"plans"`
	NewEvents     *int64           `json:"new_events,omitempty"`
	NewPlans      *int64           `json:"new_plans,omitempty"`
}

func runLogsImport(ctx context.Context, stdin io.Reader, w io.Writer, path string, f logsImportFlags, now time.Time) error {
	opt, err := f.src.options()
	if err != nil {
		return err
	}
	g := &pglog.Ingest{Database: f.database, Cluster: f.src.cluster}
	if f.window.last != "" || f.window.from != "" || f.window.to != "" {
		if f.window.last == "" && f.window.from == "" {
			f.window.from = "0001-01-01"
		}
		if g.From, g.To, err = f.window.window(now); err != nil {
			return err
		}
		if f.follow && f.window.to == "" {
			g.To = time.Time{}
		}
	}
	var hist *history.Store
	var target telemetry.Target
	if !f.noStore {
		if f.database != "" {
			return usageErrf("--database is for --no-store; with a history the target decides")
		}
		if hist, target, err = importTarget(f.window); err != nil {
			return err
		}
		defer hist.Close() //nolint:errcheck // every import is already committed
		g.Database, g.VersionNum = target.Database, target.VersionNum
	}
	if g.Database == "" {
		return usageErrf("--no-store needs --database, to know whose records to keep")
	}

	sum := &importSummary{SchemaVersion: "1.0.0", Database: g.Database, ByCategory: map[string]int64{}, BySeverity: map[string]int64{}, BySQLState: map[string]int64{}}
	if hist != nil {
		sum.NewEvents, sum.NewPlans = new(int64), new(int64)
	}
	keep := func(recs []pglog.Record) error {
		var evs []telemetry.LogEvent
		var plans []telemetry.PlanRecord
		for _, r := range recs {
			ev, pl, ok := g.Add(r)
			if pl != nil {
				plans = append(plans, *pl)
			}
			if !ok {
				continue
			}
			evs = append(evs, ev)
			sum.ByCategory[ev.Category]++
			sum.BySeverity[ev.Severity]++
			if ev.SQLState != "" {
				sum.BySQLState[ev.SQLState]++
			}
			if f.jsonOut {
				b, err := json.Marshal(ev)
				if err != nil {
					return err
				}
				fmt.Fprintln(w, string(b))
			}
		}
		sum.Events, sum.Plans = sum.Events+int64(len(evs)), sum.Plans+int64(len(plans))
		if hist == nil || len(evs)+len(plans) == 0 {
			return nil
		}
		ne, np, err := hist.ImportLogs(target, evs, plans)
		*sum.NewEvents, *sum.NewPlans = *sum.NewEvents+ne, *sum.NewPlans+np
		return err
	}

	if path == "-" {
		sum.Read, err = importStream(stdin, f.format, opt, keep)
	} else {
		sum.Read, err = importFiles(ctx, path, opt, f.follow, keep)
	}
	if err != nil {
		return err
	}
	sum.LeftOut = g.Left
	if f.jsonOut {
		return json.NewEncoder(w).Encode(sum)
	}
	sum.print(w)
	return nil
}

func importTarget(f historyFlags) (*history.Store, telemetry.Target, error) {
	path, err := f.path, error(nil)
	if path == "" {
		if path, err = history.DefaultPath(); err != nil {
			return nil, telemetry.Target{}, err
		}
	}
	if _, err := os.Stat(path); err != nil {
		return nil, telemetry.Target{}, usageErrf("there is no history to add to yet: run `pgbot monitor run` first, or use --no-store --database NAME")
	}
	h, err := history.Open(path, history.Limits{})
	if err != nil {
		return nil, telemetry.Target{}, err
	}
	t, err := h.Target(f.opt.Target)
	if err != nil {
		h.Close() //nolint:errcheck // the first error matters
		return nil, telemetry.Target{}, err
	}
	return h, t, nil
}

func importStream(r io.Reader, format string, opt pglog.Options, keep func([]pglog.Record) error) (pglog.Counts, error) {
	kind, ok := map[string]pglog.Format{"json": pglog.FormatJSON, "csv": pglog.FormatCSV, "text": pglog.FormatStderr}[format]
	if !ok {
		return pglog.Counts{}, usageErrf("standard input needs --format json, csv or text")
	}
	s, err := pglog.NewScanner(kind, opt, 0, false)
	if err != nil {
		return pglog.Counts{}, usageErrf("%v", err)
	}
	buf := make([]byte, 1<<20)
	for {
		n, err := io.ReadFull(r, buf)
		if kerr := keep(s.Feed(buf[:n])); kerr != nil {
			return s.Counts, kerr
		}
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) {
			return s.Counts, keep(s.Flush(true))
		}
		if err != nil {
			return s.Counts, err
		}
	}
}

func importFiles(ctx context.Context, path string, opt pglog.Options, follow bool, keep func([]pglog.Record) error) (pglog.Counts, error) {
	t, err := pglog.NewTail(pglog.Local{Path: path}, opt, "", true)
	if err != nil {
		return pglog.Counts{}, usageErrf("%v", err)
	}
	counts := func() pglog.Counts { c, _ := t.Counts(); return c }
	for {
		recs, more, err := t.Read(ctx, logBytesPerPoll)
		if err != nil && (!follow || !errors.Is(err, pglog.ErrNoLogFiles)) {
			if errors.Is(err, pglog.ErrNoLogFiles) {
				return counts(), usageErrf("%s: %v", path, err)
			}
			return counts(), err
		}
		if err := keep(recs); err != nil {
			return counts(), err
		}
		if more {
			continue
		}
		if !follow {
			return counts(), keep(t.Finish())
		}
		select {
		case <-ctx.Done(): // Ctrl+C is how following ends; an open record is left out
			return counts(), nil
		case <-time.After(time.Second):
		}
	}
}

func (s *importSummary) print(w io.Writer) {
	fmt.Fprintf(w, "%d log records read, %d events of database %s, %d plans\n", s.Read.Records, s.Events, s.Database, s.Plans)
	if s.NewEvents != nil {
		fmt.Fprintf(w, "stored %d new events and %d new plans; the rest was already in the history\n", *s.NewEvents, *s.NewPlans)
	}
	for _, x := range []struct {
		title string
		m     map[string]int64
	}{{"category", s.ByCategory}, {"severity", s.BySeverity}, {"SQLSTATE", s.BySQLState}} {
		if len(x.m) == 0 {
			continue
		}
		fmt.Fprintf(w, "\nBy %s\n", x.title)
		for _, k := range slices.SortedFunc(maps.Keys(x.m), func(a, b string) int { return cmp.Or(cmp.Compare(x.m[b], x.m[a]), cmp.Compare(a, b)) }) {
			fmt.Fprintf(w, "  %-16s %8d\n", k, x.m[k])
		}
	}
	first := true
	for _, x := range []struct {
		n    int64
		what string
	}{{s.LeftOut.OtherDatabase, "of other databases"}, {s.LeftOut.Cluster, "naming no database (--cluster-logs keeps them)"},
		{s.LeftOut.Routine, "routine (connections, statement logging)"}, {s.LeftOut.Own, "caused by PGBot"}, {s.LeftOut.OutOfRange, "outside the period"},
		{s.Read.Malformed, "not readable as log records"}, {s.Read.Oversized, "longer than 1 MB"}, {s.Read.BadTime, "without a usable time (see --log-timezone)"}} {
		if x.n > 0 {
			if first {
				fmt.Fprintln(w, "\nLeft out")
				first = false
			}
			fmt.Fprintf(w, "  %8d %s\n", x.n, x.what)
		}
	}
	if s.LeftOut.BadPlans > 0 {
		fmt.Fprintf(w, "\n%d plans could not be read; auto_explain.log_format must be json\n", s.LeftOut.BadPlans)
	}
}
