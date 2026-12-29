package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/pgrundev/pgbot/internal/advisor"
	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/collect"
	"github.com/pgrundev/pgbot/internal/conn"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/render"
)

const (
	waitHistoryLength = 24 * time.Hour     // recorded waits older than this describe another day
	capturedPlanAge   = 7 * 24 * time.Hour // a plan older than this may no longer be used
	liveSampleLength  = 5 * time.Second
	liveSampleHz      = 10
	lockLooks         = 3
	maxPlannedText    = 100_000 // bytes of a statement
)

var analyzeQueries = analyzeTopQueries

func runQueriesAnalyze(cmd *cobra.Command, args []string, f inspectFlags, asJSON bool) error {
	connString := firstNonEmpty(argAt(args, 0), os.Getenv("DATABASE_URL"), os.Getenv("PGBOT_DATABASE_URL"), pgServiceFallback())
	if connString == "" {
		return fmt.Errorf("no connection string (pass one or set $DATABASE_URL)")
	}
	ctx, cancel := context.WithTimeout(cmd.Context(), f.timeout)
	defer cancel()
	r, err := analyzeQueries(ctx, connString, f)
	if err != nil {
		return err
	}
	if asJSON {
		return writeDoc(cmd.OutOrStdout(), r)
	}
	return render.TopQueries(cmd.OutOrStdout(), r, useColor(f.noColor), terminalWidth())
}

// analyzeQueriesTool is `pgbot queries --analyze --json` over MCP.
func analyzeQueriesTool(ctx context.Context, args json.RawMessage) (string, error) {
	dsn, err := dsnFromArgs(args)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	r, err := analyzeQueries(ctx, dsn, inspectFlags{timeout: time.Minute})
	if err != nil {
		return "", err
	}
	return marshal(r)
}

// analyzeTopQueries collects the evidence and has package analysis judge it. It
// reads the local history and store and writes to neither.
func analyzeTopQueries(ctx context.Context, connString string, f inspectFlags) (*analysis.TopReport, error) {
	advised, ev, err := adviseEvidence(ctx, connString, adviseFlags{top: 15, minImprovement: 0.5, timeout: f.timeout,
		deep: deepFlags{kind: "all", noStore: true, readHistory: true, history: f.historyPath,
			since: time.Duration(analysis.WindowDefaults.LengthSeconds) * time.Second}})
	if err != nil {
		return nil, err
	}
	c := ev.Snapshot
	in := analysis.TopEvidence{Snapshot: c, Report: advised, Advisors: ev, Plans: map[int64]analysis.TopPlan{}}
	top := analysis.SelectTop(c)
	if len(top) == 0 {
		return analysis.TopQueries(in), nil
	}
	captured := ev.Plans
	var note string
	var more []*plan.Document
	in.History, more, note = recordedWaits(f.historyPath, c)
	captured = append(captured, more...)

	target, err := conn.Connect(ctx, connString)
	if err != nil {
		return nil, fmt.Errorf("connect: %s", conn.RedactConnString(err.Error()))
	}
	defer target.Close()
	target.Warm(ctx)

	window := time.Duration(0) // the history knows them all
	for _, q := range top {
		if !in.History.Has(q.QueryID) {
			window = liveSampleLength
		}
	}
	in.Live = collect.SampleQueries(ctx, target, liveSampleHz, window, lockLooks)
	collectPlans(ctx, target, top, captured, c.CollectedAt, in.Plans)
	in.Sizes, _ = plan.Sizes(ctx, target, tablesOf(in.Plans)) // unknown sizes are said to be unknown

	r := analysis.TopQueries(in)
	if note != "" {
		r.Notes = append(r.Notes, note)
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("ran out of time; allow more with --timeout: %w", err)
	}
	return r, nil
}

// recordedWaits reads the last day of `pgbot monitor run`. Trouble with it is a
// note: a live sample answers as well.
func recordedWaits(path string, c *model.Context) (w *analysis.WaitHistory, plans []*plan.Document, note string) {
	h, err := history.OpenExisting(path)
	if errors.Is(err, history.ErrNoHistory) {
		return nil, nil, ""
	}
	if err != nil {
		return nil, nil, "the monitor history was not used: it cannot be read: " + err.Error()
	}
	defer h.Close() //nolint:errcheck // nothing was written
	to := c.CollectedAt.Add(time.Second)
	w, err = h.Waits(c.Fingerprint, to.Add(-waitHistoryLength), to)
	if errors.Is(err, history.ErrNoHistory) { // other databases only
		return nil, nil, ""
	}
	if err != nil {
		return nil, nil, "the monitor history was not used: it cannot be read: " + err.Error()
	}
	recs, err := h.PlansAround(c.Fingerprint, to, to, to)
	if err != nil {
		note = "captured plans cannot be read: " + err.Error()
	}
	for _, r := range recs {
		if d, err := plan.DecodeDocument(r.Plan); err == nil {
			plans = append(plans, d)
		}
	}
	return w, plans, note
}

// collectPlans finds a plan for every query: the newest one captured from a real
// run, else the planner's own, which it is asked for without running the query.
func collectPlans(ctx context.Context, t *conn.Target, top []model.QueryStat, captured []*plan.Document, now time.Time, out map[int64]analysis.TopPlan) {
	ids := make([]int64, 0, len(top))
	for _, q := range top {
		var newest *plan.Document
		for _, d := range captured {
			if d.QueryID == strconv.FormatInt(q.QueryID, 10) && d.Linkage == plan.LinkQueryID && d.Mode == plan.ModeExecuted &&
				d.HasTiming && now.Sub(d.ObservedAt) <= capturedPlanAge && (newest == nil || d.ObservedAt.After(newest.ObservedAt)) {
				newest = d
			}
		}
		if newest != nil {
			out[q.QueryID] = analysis.TopPlan{Doc: newest}
			continue
		}
		ids = append(ids, q.QueryID)
	}
	if len(ids) == 0 {
		return
	}
	texts, err := statementTexts(ctx, t, ids)
	for _, id := range ids {
		if err != nil {
			out[id] = analysis.TopPlan{Unavailable: "its text could not be read from pg_stat_statements"}
			continue
		}
		out[id] = askPlanner(ctx, t, id, texts[id])
	}
}

// statementTexts reads the unscrubbed text of statements, to plan them. It is
// neither shown nor stored.
func statementTexts(ctx context.Context, t *conn.Target, ids []int64) (map[int64]string, error) {
	rows, err := t.Pool.Query(ctx, conn.Tag(fmt.Sprintf(`
		SELECT DISTINCT ON (queryid) queryid, query FROM %s
		WHERE queryid = ANY($1) AND dbid = (SELECT oid FROM pg_database WHERE datname = current_database())
		ORDER BY queryid, calls DESC`, t.Caps.Pgss("pg_stat_statements"))), ids)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, err
		}
		out[id] = text
	}
	return out, rows.Err()
}

func askPlanner(ctx context.Context, t *conn.Target, id int64, text string) analysis.TopPlan {
	no := func(format string, a ...any) analysis.TopPlan {
		return analysis.TopPlan{Unavailable: fmt.Sprintf(format, a...)}
	}
	switch {
	case strings.TrimSpace(text) == "":
		return no("its text is no longer in pg_stat_statements")
	case len(text) > maxPlannedText:
		return no("its text is too long")
	case advisor.SanitizeSelect(text) == "":
		return no("pgbot only plans a single plain SELECT, not a write, a WITH query or a utility command")
	case t.Caps.VersionNum < 160000 && plan.HasPlaceholders(text):
		return no("PostgreSQL plans a query without its parameter values only from version 16 on")
	}
	js, generic, err := plan.FetchVerbose(ctx, t, text)
	if err != nil {
		return no("%s", strings.TrimPrefix(strings.TrimPrefix(err.Error(), "explain: "), "not planned: "))
	}
	d, err := plan.Import(js, plan.ImportOptions{ObservedAt: time.Now(), VersionNum: t.Caps.VersionNum, QueryID: strconv.FormatInt(id, 10)})
	if err != nil {
		return no("the answer of the planner could not be read")
	}
	return analysis.TopPlan{Doc: d, Generic: generic && plan.HasPlaceholders(text)}
}

func tablesOf(plans map[int64]analysis.TopPlan) (names []string) {
	for _, p := range plans {
		if s := p.Doc.TopStep(); s != nil && s.Node.Relation != "" {
			names = append(names, s.Node.Relation)
		}
	}
	return names
}
