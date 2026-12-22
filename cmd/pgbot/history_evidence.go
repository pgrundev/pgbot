package main

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/pgrundev/pgbot/internal/analysis"
	"github.com/pgrundev/pgbot/internal/history"
	"github.com/pgrundev/pgbot/internal/model"
	"github.com/pgrundev/pgbot/internal/plan"
	"github.com/pgrundev/pgbot/internal/store"
)

// collectedEvidence is what the monitor history adds to the query advisor.
type collectedEvidence struct {
	windows *analysis.WindowPair // the comparison to use, of either source
	plans   []*plan.Document
	note    string // which source was used, or why not this one
}

// readHistoryWindows compares the last length of `pgbot monitor run` with the
// time before it. The history samples continuously, so it is preferred to the
// stored inspect runs, unless it missed more than half of a period and the
// stored runs can answer. Trouble with it never fails the command.
func readHistoryWindows(path string, c *model.Context, length time.Duration, stored *analysis.WindowPair) collectedEvidence {
	out := collectedEvidence{windows: stored}
	h, err := history.OpenExisting(path)
	if errors.Is(err, history.ErrNoHistory) {
		return out
	}
	if err != nil {
		out.note = "the monitor history cannot be read: " + err.Error()
		return out
	}
	defer h.Close() //nolint:errcheck // nothing was written
	base, cur, reason, err := h.Windows(c.Fingerprint, c.CollectedAt, length)
	switch {
	case errors.Is(err, history.ErrNoHistory): // other databases only
		return out
	case err != nil:
		reason = "it cannot be read: " + err.Error()
	}
	if reason != "" {
		out.note = "the monitor history was not used: " + reason
	} else {
		pair := &analysis.WindowPair{Source: analysis.SourceHistory, Baseline: queryWindow(base), Current: queryWindow(cur)}
		usable := stored != nil && stored.Baseline != nil && stored.Current != nil
		if !pair.Observed() && usable {
			out.note = "the monitor history observed less than half of a period, so stored inspect runs were compared instead"
		} else {
			out.windows = pair
			if usable {
				out.note = "compared periods of the monitor history; stored inspect runs were not needed"
			}
		}
	}
	// Plans matter for whichever comparison was chosen.
	if w := out.windows; w != nil && w.Baseline != nil && w.Current != nil {
		recs, err := h.PlansAround(c.Fingerprint, w.Baseline.From, w.Current.From, w.Current.To)
		if err != nil {
			out.note = strings.TrimPrefix(out.note+"; captured plans cannot be read: "+err.Error(), "; ")
		}
		for _, r := range recs {
			if d, err := plan.DecodeDocument(r.Plan); err == nil {
				out.plans = append(out.plans, d)
			}
		}
	}
	return out
}

func queryWindow(w *history.Window) *analysis.QueryWindow {
	q := &analysis.QueryWindow{From: w.From, To: w.To, CoveredSeconds: w.StatementSeconds, Queries: w.Queries, Load: w.Load}
	// Below half, the comparison itself says so.
	if wall := w.To.Sub(w.From).Seconds(); w.StatementSeconds < 0.9*wall && w.StatementSeconds >= 0.5*wall {
		why := "statement counters were not read all the time"
		if len(w.Gaps) > 0 {
			why = fmt.Sprintf("%d gap(s), the first: %s", len(w.Gaps), w.Gaps[0].Reason)
		}
		q.Weak = append(q.Weak, fmt.Sprintf("%.0f%% of the period was observed (%s)", 100*w.StatementSeconds/wall, why))
	}
	if w.Coverage.Dropped > 0 {
		zero := 0.0
		q.Floor = &zero // the list was cut at some point, so absence proves nothing
		q.Weak = append(q.Weak, "the collector dropped records at its limits, so small queries can be missing")
	}
	return q
}

// historyEvidence is the same for an inspection, which compares with c.Baseline
// when there is no usable history.
func historyEvidence(f inspectFlags, c *model.Context) analysis.Evidence {
	got := readHistoryWindows(f.historyPath, c, 15*time.Minute, analysis.WindowsFromSnapshots(nil, c.Baseline, c))
	ev := analysis.Evidence{Windows: got.windows, Plans: got.plans, PlanFlags: planFlags(f.storePath, f.historyPath)}
	if st, err := store.Open(f.storePath); err == nil {
		defer st.Close()
		if ps, err := st.PlansFor(c.Fingerprint); err == nil {
			ev.Plans = append(ev.Plans, ps...)
		}
	}
	return ev
}

// planFlags repeats non-default places, so that a printed command finds the
// same plans.
func planFlags(storePath, historyPath string) string {
	var b strings.Builder
	for _, f := range [][2]string{{"--store", storePath}, {"--history", historyPath}} {
		if f[1] != "" {
			fmt.Fprintf(&b, " %s %s", f[0], shellArg(f[1]))
		}
	}
	return b.String()
}

// shellArg quotes s for a POSIX shell when it needs it.
func shellArg(s string) string {
	if strings.Trim(s, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789_./:@%+=-") == "" {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// historyPlan looks a plan id up in the monitor history; nil when it is not there.
func historyPlan(path, id string) (*plan.Document, error) {
	h, err := history.OpenExisting(path)
	if errors.Is(err, history.ErrNoHistory) || errors.Is(err, os.ErrPermission) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer h.Close() //nolint:errcheck // nothing was written
	r, err := h.Plan(id)
	if err != nil || r == nil {
		return nil, err
	}
	return plan.DecodeDocument(r.Plan)
}
