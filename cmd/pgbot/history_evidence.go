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
	note    string // why the history was not used
}

// readHistoryWindows compares the last length of `pgbot monitor run` with the
// time before it; zero is the default length. The history samples continuously, so it is preferred to the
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
	pair, err := h.Windows(c.Fingerprint, c.CollectedAt, length)
	switch {
	case errors.Is(err, history.ErrNoHistory): // other databases only
		return out
	case err != nil:
		out.note = "the monitor history was not used: it cannot be read: " + err.Error()
	case pair.Unavailable != "":
		out.note = pair.Unavailable
	case !pair.Observed() && stored != nil && stored.Baseline != nil && stored.Current != nil:
		out.note = "the monitor history observed less than half of a period, so stored inspect runs were compared instead"
	default:
		out.windows = pair // the comparison names its source
	}
	// Plans matter for whichever comparison was chosen.
	if w := out.windows; w != nil && w.Baseline != nil && w.Current != nil {
		recs, err := h.PlansAround(c.Fingerprint, w.Baseline.From, w.Current.From, c.CollectedAt.Add(time.Second))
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

// historyEvidence is the same for an inspection, which compares with c.Baseline
// when there is no usable history.
func historyEvidence(f inspectFlags, c *model.Context) analysis.Evidence {
	got := readHistoryWindows(f.historyPath, c, 0, analysis.WindowsFromSnapshots(nil, c.Baseline, c))
	ev := analysis.Evidence{Windows: got.windows, Plans: got.plans, PlanFlags: planFlags(f.storePath, f.historyPath)}
	if st, err := store.Open(f.storePath); err == nil {
		defer st.Close()
		if ps, err := st.PlansFor(c.Fingerprint); err == nil {
			ev.Plans = append(ev.Plans, ps...)
		}
	}
	return ev
}

// historyMemory adds what the monitor measured for the question whether work_mem
// fits. Trouble with the file leaves it open, and the report then says so.
func historyMemory(path string, c *model.Context) {
	h, err := history.OpenExisting(path)
	if err != nil {
		return
	}
	defer h.Close() //nolint:errcheck // nothing was written
	peak, host, err := h.Memory(c.Fingerprint, c.CollectedAt)
	if err != nil {
		return
	}
	if peak != nil && (c.ActivePeak == nil || peak.Sessions >= c.ActivePeak.Sessions) {
		c.ActivePeak = peak
	}
	c.HostMemory = host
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
